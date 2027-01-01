package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xiaobei/singbox-manager/internal/fileutil"
	"github.com/xiaobei/singbox-manager/internal/kernel"
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

// processIdentity 既校验实例参数，也记录启动时间以拒绝复用的 PID。
type processIdentity struct {
	PID        int    `json:"pid"`
	Created    int64  `json:"created"`
	Executable string `json:"executable"`
	Config     string `json:"config"`
	Directory  string `json:"directory"`
	ConfigHash string `json:"config_hash,omitempty"`
	// desktopTun 标记由系统授权助手启动的内核：它只有授权会话能停止，普通信号会失败。
	DesktopTun bool `json:"desktop_tun,omitempty"`
}

// ProcessManager 的 opMu 覆盖完整生命周期/应用事务，mu 仅保护进程状态。
type ProcessManager struct {
	singboxPath, configPath, dataDir, pidFile string
	desktop                                   bool
	opMu                                      sync.RWMutex
	mu                                        sync.RWMutex
	identity                                  processIdentity
	maxLogs                                   int
	inspect                                   func(int) (processIdentity, error)
	healthWindow, healthTimeout               time.Duration
	versionMu                                 sync.Mutex
	versionKey                                versionKey
	versionOut                                string
	relayDone                                 chan struct{} // 当前实例的日志转发器退出后关闭，由 opMu 保护
	logStart                                  int64         // 当前实例启动前的日志长度，由 opMu 保护

	tunSession desktopTunSession // guarded by opMu
	// tunVerify 缓存“该 PID 仍是授权助手创建的 TUN 内核”的核实结果，
	// 避免状态轮询每次都读取进程参数。用独立互斥锁：matches() 会在 RLock 下调用。
	tunVerifyMu sync.Mutex
	tunVerify   tunVerifyState
	// probeCache 缓存短时间内的“仍是受管实例”核实结果：macOS 无 cgo 时核实要 fork
	// lsof/ps，而状态轮询每 5 秒会查两次状态。只缓存确认存活的结果，
	// 进程退出仍由 cmd.Wait 立即清除身份。
	probeMu    sync.Mutex
	probeCache probeCacheState
	// exitMu 保护意外退出回调与“主动停止”标记：只有确认不是管理器发起的停止，
	// 才把内核退出记为意外退出并交给上层决定是否自动重启。
	exitMu       sync.Mutex
	exitHandler  func(pid int, reason string)
	expectedExit processIdentity
	// jail 持有者与开关：仅 Linux 桌面应用会构造持有者，其他模式保持 nil，不碰 per-uid 的 jail pid 文件。
	jail        *JailNetns // guarded by opMu
	jailEnabled bool       // guarded by opMu
	// coreJob 是 Windows 桌面用于“关闭句柄即终止内核”的 Job Object；其他平台恒为 0。
	coreJob uintptr // guarded by mu
}

// versionKey 标识内核二进制；替换或更新文件后自动失效，避免状态轮询反复启动子进程。
type versionKey struct {
	path    string
	size    int64
	modTime int64
}

func NewProcessManager(singboxPath, configPath, dataDir string) *ProcessManager {
	return newProcessManager(singboxPath, configPath, dataDir, false)
}

func NewDesktopProcessManager(singboxPath, configPath, dataDir string) *ProcessManager {
	return newProcessManager(singboxPath, configPath, dataDir, true)
}

func newProcessManager(singboxPath, configPath, dataDir string, desktop bool) *ProcessManager {
	// 首次启动可能需要下载规则集；仍要求持续存活和本地 API 就绪，但给冷启动留出时间。
	pm := &ProcessManager{singboxPath: absolutePath(singboxPath), configPath: absolutePath(configPath), dataDir: absolutePath(dataDir), desktop: desktop, maxLogs: 1000, healthWindow: time.Second, healthTimeout: 30 * time.Second, inspect: inspectProcess}
	pm.pidFile = filepath.Join(pm.dataDir, "singbox.pid")
	pm.recoverProcess()
	// 桌面模式不接管上一实例：身份文件丢失（旧版本失联时被清掉）也要找回仍在运行的受管内核。
	if desktop && singboxPath != "" && configPath != "" {
		pm.stopStrayCores()
	}
	return pm
}

func absolutePath(path string) string {
	p, err := filepath.Abs(path)
	if err == nil {
		path = p
	}
	// 新配置尚不存在时仍解析已有父目录（macOS /var -> /private/var）。
	parent := filepath.Clean(path)
	var suffix []string
	for {
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return resolved
		}
		next := filepath.Dir(parent)
		if next == parent {
			return filepath.Clean(path)
		}
		suffix = append(suffix, filepath.Base(parent))
		parent = next
	}
}

func (pm *ProcessManager) expected(id processIdentity) bool {
	return id.PID > 0 && id.Created > 0 && equalProcessPath(id.Executable, pm.singboxPath) && equalProcessPath(id.Config, pm.configPath) && equalProcessPath(id.Directory, pm.dataDir)
}

func equalProcessPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// errCoreNotInspectable 表示刚启动的进程因 exec 时获得文件能力（AT_SECURE）而不可 dump：
// 同一用户也读不到它的 /proc/<pid>/{cwd,exe}，管理器无法核实自己启动的是什么。
var errCoreNotInspectable = errors.New("内核进程不可检查")

// coreNotInspectableError 说明桌面版为什么不支持带文件能力的内核二进制，并给出恢复命令。
func coreNotInspectableError(kernelPath string) error {
	path := kernelPath
	if path == "" {
		path = "<数据目录>/bin/sing-box"
	}
	return fmt.Errorf("无法核实刚启动的内核：内核二进制带文件能力（setcap）时，管理器读不到它的 /proc/<pid>/{cwd,exe}，"+
		"桌面版因此无法确认自己启动的内核。桌面版不建议 setcap：请执行 sudo setcap -r %s 后重试；"+
		"需要 TUN 时用「设置 → TUN 虚拟网卡模式」请求系统授权", path)
}

func (id processIdentity) matches(live processIdentity) bool {
	return id.PID == live.PID && id.Created == live.Created &&
		equalProcessPath(id.Executable, live.Executable) && equalProcessPath(id.Config, live.Config) &&
		equalProcessPath(id.Directory, live.Directory)
}

// errForeignProcess 表示 PID 仍存在，但命令行参数不属于本管理器管理的实例（PID 已被复用）。
var errForeignProcess = errors.New("进程不属于此管理器")

// processProbe 区分三种核实结果：确认是我们的实例、确认不是（已退出或 PID 被复用）、
// 以及暂时无法核实（读取进程信息失败、超时、权限不足）。最后一种不能当作已退出处理，
// 否则仍在转发流量的内核会被管理器静默放弃，状态、停止和配置应用全部失准。
type processProbe int

const (
	processGone processProbe = iota
	processOwned
	processUnknown
)

// probeCacheTTL 是“确认存活”结果的复用窗口：状态轮询 5 秒一次且一次查两遍状态，
// macOS 无 cgo 时每次核实都要 fork lsof/ps。进程退出仍由 cmd.Wait 立即清除身份。
const probeCacheTTL = 2 * time.Second

type probeCacheState struct {
	id    processIdentity
	at    time.Time
	state processProbe
}

// matches 只报告“确认仍是记录的实例”，用于发信号等安全判断。
func (pm *ProcessManager) matches(id processIdentity) bool {
	return pm.probeFresh(id) == processOwned
}

// probe 供状态查询等只读高频路径使用：确认存活的结果在短窗口内复用。
func (pm *ProcessManager) probe(id processIdentity) processProbe {
	if id.PID <= 0 {
		return processGone
	}
	pm.probeMu.Lock()
	cached := pm.probeCache
	pm.probeMu.Unlock()
	if cached.state == processOwned && cached.id == id && time.Since(cached.at) < probeCacheTTL {
		return processOwned
	}
	state := pm.probeFresh(id)
	if state == processOwned {
		pm.probeMu.Lock()
		pm.probeCache = probeCacheState{id: id, at: time.Now(), state: state}
		pm.probeMu.Unlock()
	}
	return state
}

// probeFresh 每次重新核实身份。只有确认进程已不存在、PID 被复用或参数不符时才返回
// processGone；读取失败且进程仍在时返回 processUnknown，保留身份等待下次核实。
func (pm *ProcessManager) probeFresh(id processIdentity) processProbe {
	if id.PID <= 0 {
		return processGone
	}
	if id.DesktopTun {
		// TUN 内核以系统授权身份运行，普通用户读不到它的工作目录，
		// 只能按 PID 存活 + 助手私有命令行布局核实，避免误认复用后的 PID。
		if !processAlive(id.PID) {
			return processGone
		}
		if pm.tunSession == nil {
			if pm.verifiedTunCore(id.PID) {
				return processOwned
			}
			// 核实失败可能是权限不足或临时错误：不能据此丢掉仍在运行的授权内核。
			return processUnknown
		}
		pid, err := pm.tunSession.pid()
		if err != nil {
			// 会话抖动时不能把仍在接管流量的内核当成没运行。
			return processOwned
		}
		if pid == id.PID {
			return processOwned
		}
		return processGone
	}
	live, err := pm.inspect(id.PID)
	if err != nil {
		if errors.Is(err, errForeignProcess) || !processAlive(id.PID) {
			return processGone
		}
		return processUnknown
	}
	if id.matches(live) {
		return processOwned
	}
	return processGone
}

func (pm *ProcessManager) recoverProcess() {
	raw, err := os.ReadFile(pm.pidFile)
	if err != nil {
		return
	}
	var saved processIdentity
	if json.Unmarshal(raw, &saved) != nil {
		// 兼容旧整数 PID，但必须重新验证全部实例参数。
		saved.PID, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
	}
	// 授权助手启动的内核无法用普通信号停止：先核实它确实是助手创建的内核，
	// 保留身份让状态如实报告，并由关闭流程走提权兜底。
	if saved.DesktopTun && pm.desktop {
		if processAlive(saved.PID) && pm.expected(saved) && verifyTunCorePid(saved.PID) {
			pm.mu.Lock()
			pm.identity = saved
			pm.mu.Unlock()
			logger.Printf("发现上一会话遗留的 TUN 内核（PID %d），等待关闭或重新授权", saved.PID)
			return
		}
		// 进程已退出或 PID 已被复用：清掉记录，避免对无关进程发信号。
		if err := os.Remove(pm.pidFile); err != nil && !os.IsNotExist(err) {
			logger.Printf("删除过期的 TUN 内核身份失败: %v", err)
		}
		return
	}
	live, err := pm.inspectRetry(saved.PID)
	live.ConfigHash = saved.ConfigHash
	if err != nil || !pm.expected(live) || (saved.Created != 0 && !saved.matches(live)) {
		// 不删除可能属于另一个配置实例的身份文件。
		return
	}
	if pm.desktop {
		// 4.1：桌面模式不接管上一实例，发现它仍在运行就停掉。
		if err := pm.stopProcess(live); err != nil {
			// 停止失败时保留身份文件：本轮遗留扫描和下一次启动还要靠它找回这个内核。
			logger.Printf("停止上一实例失败: %v", err)
			return
		}
		if err := os.Remove(pm.pidFile); err != nil && !os.IsNotExist(err) {
			logger.Printf("删除上一实例 pid 文件失败: %v", err)
		}
		return
	}
	pm.mu.Lock()
	pm.identity = live
	pm.mu.Unlock()
	if err := pm.saveIdentity(live); err != nil {
		logger.Printf("保存进程身份失败")
	}
	go pm.monitorProcess(live)
}

// inspectRetry 给启动恢复一次重试机会：macOS 无 cgo 时核实依赖 lsof/ps 子进程，
// 机器刚唤醒或负载高时可能瞬时失败。只有进程仍存活、且不是参数不符才重试。
func (pm *ProcessManager) inspectRetry(pid int) (processIdentity, error) {
	live, err := pm.inspect(pid)
	for attempt := 0; err != nil && !errors.Is(err, errForeignProcess) && attempt < 2 && processAlive(pid); attempt++ {
		time.Sleep(150 * time.Millisecond)
		live, err = pm.inspect(pid)
	}
	return live, err
}

func (pm *ProcessManager) saveIdentity(id processIdentity) error {
	raw, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return atomicWrite(pm.pidFile, raw, 0600)
}

func (pm *ProcessManager) currentIdentity() processIdentity {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.identity
}

func (pm *ProcessManager) clearIdentity(id processIdentity) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.identity != id {
		return
	}
	pm.identity = processIdentity{}
	// 旧监视器退出不能删除后来启动的实例所写的新 PID 文件。
	if raw, err := os.ReadFile(pm.pidFile); err == nil {
		var saved processIdentity
		if json.Unmarshal(raw, &saved) == nil && saved == id {
			_ = os.Remove(pm.pidFile)
		}
	}
}

func (pm *ProcessManager) monitorProcess(id processIdentity) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if pm.currentIdentity() != id {
			return
		}
		switch pm.probeFresh(id) {
		case processOwned:
		case processGone:
			pm.clearIdentity(id)
			// 恢复接管的实例没有 cmd.Wait，退出原因只能记为未知；
			// 这里走同一套上报路径，意外退出时上层仍能触发自动重启。
			pm.reportCoreExit(id, nil)
			return
		default:
			// 暂时无法核实：保留身份，下一轮继续核实。
		}
	}
}

// running 在三态核实下工作：确认不在才清身份；暂时无法核实时保留身份并继续按运行中报告，
// 避免把仍在转发流量的内核当成未运行（随后再启动第二个内核或遗忘原实例）。
func (pm *ProcessManager) running() bool {
	id := pm.currentIdentity()
	switch pm.probe(id) {
	case processOwned:
		return true
	case processGone:
		if id.PID > 0 {
			pm.clearIdentity(id)
			logger.Printf("sing-box 实例已退出或进程身份不再匹配（PID %d），停止追踪", id.PID)
		}
		return false
	default:
		return true
	}
}

func (pm *ProcessManager) start() error {
	return pm.startMatching("")
}

func (pm *ProcessManager) startMatching(checkedHash string) error {
	if pm.running() {
		return fmt.Errorf("sing-box 已经在运行")
	}
	raw, err := os.ReadFile(pm.configPath)
	if err != nil {
		return fmt.Errorf("读取配置失败: %w", err)
	}
	if err := pm.validatePlatformConfig(raw); err != nil {
		return err
	}
	hash := sha256.Sum256(raw)
	configHash := hex.EncodeToString(hash[:])
	if checkedHash != "" && checkedHash != configHash {
		return errors.New("开机检查后核心配置已变化，请重新检查")
	}
	configuredJail := configJailNetnsPath(raw)
	jailInConfig := configuredJail != "" || configHasJailInbound(raw)
	if pm.jailEnabled && configHasHostTun(raw) {
		return fmt.Errorf("jail 与宿主 TUN 入站不能同时启用，请先关闭其中一个")
	}
	useTunHelper := pm.desktop && !pm.jailEnabled && desktopTunAuthorizationAvailable() &&
		configHasHostTun(raw) && !tuncap.DetectDesktop(pm.singboxPath).Available
	if useTunHelper && pm.tunSession == nil {
		return fmt.Errorf("请先在桌面应用中授权 TUN")
	}
	if err := pm.checkDesktopTunCandidate(raw); err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch {
	case pm.jailEnabled:
		if pm.jail == nil || !pm.jail.Running() {
			return fmt.Errorf("jail 持有者未就绪")
		}
		// 已应用配置必须指向当前持有者，否则可能挂到被复用 pid 的命名空间上。
		if configuredJail != pm.jail.Path() {
			return fmt.Errorf("已应用配置里的 jail 命名空间（%s）与当前持有者（%s）不一致，请重新应用配置", configuredJail, pm.jail.Path())
		}
		// sing-box 必须在持有者的用户命名空间里启动，否则在 jail 命名空间建 tun 会报 operation not permitted。
		cmd = exec.Command("nsenter", "-t", strconv.Itoa(pm.jail.Pid()), "-U", "--preserve-credentials", "--", pm.singboxPath, "run", "-c", pm.configPath)
	case jailInConfig:
		// jail 已关闭但已应用配置仍引用 jail 命名空间：不能裸跑，否则会挂到失效或被复用的 pid 上。
		return fmt.Errorf("已应用配置仍包含 jail 命名空间，但 jail 已关闭，请重新应用配置")
	default:
		cmd = exec.Command(pm.singboxPath, "run", "-c", pm.configPath)
	}
	cmd.Dir = pm.dataDir
	pm.prepareCoreProcess(cmd)
	pm.logStart = 0
	if info, err := os.Stat(filepath.Join(pm.dataDir, "logs", "singbox.log")); err == nil {
		pm.logStart = info.Size()
	}
	output, err := pm.startLogRelay()
	if err != nil {
		return fmt.Errorf("启动独立日志转发失败: %w", err)
	}
	defer output.Close()
	if useTunHelper {
		pid, err := pm.tunSession.start(raw, output)
		if err != nil {
			return err
		}
		id := processIdentity{
			PID: pid, Created: time.Now().UnixNano(), Executable: pm.singboxPath,
			Config: pm.configPath, Directory: pm.dataDir, ConfigHash: configHash, DesktopTun: true,
		}
		pm.mu.Lock()
		pm.identity = id
		pm.mu.Unlock()
		// 身份文件用于跨会话报告和停止遗留内核，写失败不影响已授权的内核。
		if err := pm.saveIdentity(id); err != nil {
			logger.Printf("保存 TUN 内核身份失败: %v", err)
		}
		return nil
	}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 sing-box 失败: %w", err)
	}
	if err := pm.adoptCoreProcess(cmd); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("把 sing-box 交给进程管理器失败: %w", err)
	}
	// 只对刚启动且持有句柄的子进程进行失败清理。
	id, err := pm.inspectStarted(cmd.Process.Pid, pm.jailEnabled)
	if err != nil || !pm.expected(id) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		pm.closeCoreJob()
		if errors.Is(err, errCoreNotInspectable) {
			return coreNotInspectableError(pm.singboxPath)
		}
		return fmt.Errorf("启动后的进程身份验证失败: %v", err)
	}
	id.ConfigHash = configHash
	pm.mu.Lock()
	pm.identity = id
	pm.mu.Unlock()
	if err := pm.saveIdentity(id); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		pm.clearIdentity(id)
		return fmt.Errorf("保存进程身份失败: %w", err)
	}
	go func() {
		waitErr := cmd.Wait()
		pm.clearIdentity(id)
		pm.closeCoreJob()
		pm.reportCoreExit(id, waitErr)
	}()
	return nil
}

// SetCoreExitHandler 注册内核意外退出回调（管理器发起的停止不会触发）。
// 回调在进程回收后同步调用，实现方需要自行异步化，避免阻塞回收路径。
func (pm *ProcessManager) SetCoreExitHandler(handler func(pid int, reason string)) {
	pm.exitMu.Lock()
	pm.exitHandler = handler
	pm.exitMu.Unlock()
}

// reportCoreExit 区分主动停止与意外退出：只有确认不是管理器发起的停止才记为意外退出，
// 记录退出原因并交给上层决定是否自动重启。
func (pm *ProcessManager) reportCoreExit(id processIdentity, waitErr error) {
	reason := "退出状态未知"
	if waitErr != nil {
		reason = waitErr.Error()
	}
	pm.exitMu.Lock()
	expected := pm.expectedExit == id
	if expected {
		pm.expectedExit = processIdentity{}
	}
	handler := pm.exitHandler
	pm.exitMu.Unlock()
	if expected {
		logger.Printf("sing-box 已停止（PID %d）", id.PID)
		return
	}
	logger.Printf("sing-box 意外退出（PID %d）：%s", id.PID, reason)
	if handler != nil {
		handler(id.PID, reason)
	}
}

func (pm *ProcessManager) stop() error {
	id := pm.currentIdentity()
	if id.PID == 0 {
		// 关闭 Job Object 句柄会终止仍在运行的内核（Windows 桌面 4.1）。
		pm.closeCoreJob()
		return nil
	}
	if id.DesktopTun {
		// TUN 内核由系统授权助手持有，普通信号无法终止。
		err := pm.stopDesktopTunCore(id)
		if err == nil {
			pm.closeCoreJob()
		}
		return err
	}
	switch pm.probeFresh(id) {
	case processOwned:
	case processGone:
		// 确认实例已不在：清掉残留身份，不算失败。
		pm.clearIdentity(id)
		pm.closeCoreJob()
		return nil
	default:
		// 无法核实身份时不发信号、也不清身份或关闭 Job 句柄：
		// 内核可能仍在转发流量，静默当成已停止正是“失去控制权”的入口。
		return fmt.Errorf("无法核实 sing-box 进程身份（PID %d），未发送停止信号；请稍后重试", id.PID)
	}
	// 先登记主动停止，再发信号：内核退出后回收路径据此不把它记为意外退出。
	pm.exitMu.Lock()
	pm.expectedExit = id
	pm.exitMu.Unlock()
	if err := pm.stopProcess(id); err != nil {
		return err
	}
	pm.clearIdentity(id)
	pm.closeCoreJob()
	return nil
}

func (pm *ProcessManager) Start() error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	if err := pm.checkPath(pm.singboxPath, pm.configPath); err != nil {
		return err
	}
	return pm.startHealthy("")
}

func (pm *ProcessManager) startHealthy(checkedHash string) error {
	if err := pm.startMatching(checkedHash); err != nil {
		return err
	}
	if err := pm.healthy(); err != nil {
		stopErr := pm.stop()
		return errors.Join(err, stopErr)
	}
	return nil
}
func (pm *ProcessManager) Stop() error { pm.opMu.Lock(); defer pm.opMu.Unlock(); return pm.stop() }
func (pm *ProcessManager) Restart() error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	return pm.restart()
}
func (pm *ProcessManager) restart() error {
	if pm.running() && !pm.expected(pm.currentIdentity()) {
		return fmt.Errorf("实例路径已变更，请先停止原实例后再启动")
	}
	if err := pm.checkPath(pm.singboxPath, pm.configPath); err != nil {
		return err
	}
	if err := pm.stop(); err != nil {
		return err
	}
	if err := pm.start(); err != nil {
		return err
	}
	if err := pm.healthy(); err != nil {
		return errors.Join(err, pm.stop())
	}
	return nil
}
func (pm *ProcessManager) Reload() error {
	// 重启经相同健康检查；避免未经验证的 SIGHUP 在旧版内核中终止服务。
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	if !pm.running() {
		return fmt.Errorf("sing-box 未运行")
	}
	return pm.restart()
}
func (pm *ProcessManager) IsRunning() bool {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	return pm.running()
}
func (pm *ProcessManager) GetPID() int {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	if !pm.running() {
		return 0
	}
	return pm.currentIdentity().PID
}
func (pm *ProcessManager) GetLogs() []string {
	lines, err := logger.ReadTail(filepath.Join(pm.dataDir, "logs", "singbox.log"), pm.maxLogs)
	if err != nil {
		return []string{}
	}
	return lines
}
func (pm *ProcessManager) ClearLogs() {
	// 日志转发器以 O_APPEND 打开，截断不会破坏其后续写入。
	_ = os.Truncate(filepath.Join(pm.dataDir, "logs", "singbox.log"), 0)
}

// 运行中的实例保留启动身份，后续停止时仍只操作该实例。
func (pm *ProcessManager) SetPaths(binary, config string) {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	pm.singboxPath = absolutePath(binary)
	pm.configPath = absolutePath(config)
}
func (pm *ProcessManager) SetConfigPath(config string) {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	pm.configPath = absolutePath(config)
}

func (pm *ProcessManager) checkPath(binary, config string) error {
	if err := pm.checkPlatformConfig(config); err != nil {
		return err
	}
	return pm.runCheck(context.Background(), binary, config, 20*time.Second)
}

func (pm *ProcessManager) runCheck(parent context.Context, binary, config string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "check", "-c", config)
	cmd.Dir = pm.dataDir
	output, err := cmd.CombinedOutput()
	if err != nil {
		if parent.Err() != nil {
			return parent.Err()
		}
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("配置检查超时（%v 秒）: %w", timeout.Seconds(), context.DeadlineExceeded)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signal() == syscall.SIGKILL {
				return errors.New("配置检查进程被外部终止（SIGKILL），请检查系统内存和内核日志")
			}
		}
		raw, _ := os.ReadFile(config)
		detail := logger.Redact(configRedactor(raw)(strings.TrimSpace(string(output))))
		if len(detail) > 2048 {
			detail = detail[:2048]
		}
		return fmt.Errorf("配置检查失败: %w: %s", err, detail)
	}
	return nil
}

func (pm *ProcessManager) Check() error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	return pm.checkPath(pm.singboxPath, pm.configPath)
}
func (pm *ProcessManager) CheckConfig(raw []byte) error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	return pm.checkCandidate(pm.singboxPath, raw)
}
func (pm *ProcessManager) checkCandidate(binary string, raw []byte) error {
	return pm.withCandidate(raw, func(path string) error { return pm.checkPath(binary, path) })
}

func (pm *ProcessManager) withCandidate(raw []byte, check func(string) error) error {
	if !json.Valid(raw) {
		return fmt.Errorf("配置必须是合法 JSON")
	}
	if err := pm.checkDesktopTunCandidate(raw); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(pm.configPath), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(pm.configPath), ".candidate-*.json")
	if err != nil {
		return err
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return check(path)
}

// ApplyConfig 是手动和自动应用的唯一事务入口。停止状态只验证和落盘，不隐式启动。
func (pm *ProcessManager) ApplyConfig(raw []byte) error {
	return pm.applyConfig(raw, true, false)
}

// ApplyConfigAndStart also activates a stopped core. A startup failure restores
// the old config and the original stopped state.
func (pm *ProcessManager) ApplyConfigAndStart(raw []byte) error {
	return pm.applyConfig(raw, true, true)
}

// RestoreConfig 恢复发布前的配置，保留发布时写入的上一版本。
func (pm *ProcessManager) RestoreConfig(raw []byte) error {
	return pm.applyConfig(raw, false, false)
}

// StoreConfig 只校验并原子落盘配置，不改变运行中的进程。
// 关闭桌面 TUN 需要「先落盘再停进程」：停止失败也不能把带 tun 的配置写回去。
func (pm *ProcessManager) StoreConfig(raw []byte) error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	return pm.storeConfig(raw)
}

func (pm *ProcessManager) storeConfig(raw []byte) error {
	if err := pm.checkCandidate(pm.singboxPath, raw); err != nil {
		return err
	}
	old, err := os.ReadFile(pm.configPath)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if existed {
		if err := atomicWrite(pm.configPath+".previous", old, 0600); err != nil {
			return fmt.Errorf("备份配置失败: %w", err)
		}
	}
	if err := atomicWrite(pm.configPath, raw, 0600); err != nil {
		if existed {
			return errors.Join(err, atomicWrite(pm.configPath, old, 0600))
		}
		removeErr := os.Remove(pm.configPath)
		if os.IsNotExist(removeErr) {
			removeErr = nil
		}
		return errors.Join(err, removeErr)
	}
	return nil
}

// DesktopTunRunning 报告授权助手的 TUN 内核是否真的在运行，
// 以及当前是否已失去停止它所需的授权会话（orphan）。
func (pm *ProcessManager) DesktopTunRunning() (running, orphan bool) {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	id := pm.currentIdentity()
	if id.PID <= 0 || !id.DesktopTun {
		return false, false
	}
	if pm.tunSession != nil {
		// 会话还在：以助手报告的 PID 为准；会话抖动时不抹掉运行状态。
		if pid, err := pm.tunSession.pid(); err == nil {
			return pid == id.PID && pid > 0, false
		}
		return processAlive(id.PID), false
	}
	// 会话已丢失：只有确认该 PID 仍是授权助手创建的内核才认为它在运行。
	if !pm.verifiedTunCore(id.PID) {
		return false, false
	}
	return true, true
}

// tunVerifyState 缓存一次 PID 核实结果；PID 复用后残留的身份不能继续生效。
type tunVerifyState struct {
	pid   int
	at    time.Time
	alive bool
}

// verifiedTunCore 核实 PID 仍是授权助手创建的 TUN 内核（参数布局由助手私有目录决定）。
// 结果缓存数秒，避免状态轮询频繁读取进程参数。
func (pm *ProcessManager) verifiedTunCore(pid int) bool {
	pm.tunVerifyMu.Lock()
	defer pm.tunVerifyMu.Unlock()
	if pm.tunVerify.pid == pid && time.Since(pm.tunVerify.at) < 5*time.Second {
		return pm.tunVerify.alive
	}
	alive := processAlive(pid) && verifyTunCorePid(pid)
	pm.tunVerify = tunVerifyState{pid: pid, at: time.Now(), alive: alive}
	return alive
}

func (pm *ProcessManager) applyConfig(raw []byte, backup, startStopped bool) error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	if pm.running() && !pm.expected(pm.currentIdentity()) {
		return fmt.Errorf("实例路径已变更，请先停止原实例后再应用")
	}
	if err := pm.checkCandidate(pm.singboxPath, raw); err != nil {
		return err
	}
	old, err := os.ReadFile(pm.configPath)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if existed && backup {
		if err := atomicWrite(pm.configPath+".previous", old, 0600); err != nil {
			return fmt.Errorf("备份配置失败: %w", err)
		}
	}
	wasRunning := pm.running()
	if err := atomicWrite(pm.configPath, raw, 0600); err != nil {
		// rename 后的目录 fsync 也可能失败，此时同样恢复旧文件。
		if existed {
			return errors.Join(err, atomicWrite(pm.configPath, old, 0600))
		}
		removeErr := os.Remove(pm.configPath)
		if os.IsNotExist(removeErr) {
			removeErr = nil
		}
		return errors.Join(err, removeErr)
	}
	if !wasRunning && !startStopped {
		return nil
	}
	var applyErr error
	if wasRunning {
		applyErr = pm.stop()
	}
	if applyErr == nil {
		applyErr = pm.start()
	}
	if applyErr == nil {
		applyErr = pm.healthy()
	}
	if applyErr == nil {
		return nil
	}
	stopErr := pm.stop()
	if existed {
		err = atomicWrite(pm.configPath, old, 0600)
	} else {
		err = os.Remove(pm.configPath)
	}
	if err != nil {
		return errors.Join(applyErr, stopErr, fmt.Errorf("恢复配置失败: %w", err))
	}
	if stopErr != nil {
		return errors.Join(fmt.Errorf("原配置已恢复，但候选进程停止失败: %w", applyErr), stopErr)
	}
	if existed && wasRunning {
		if err = pm.start(); err == nil {
			err = pm.healthy()
		}
	}
	if err != nil {
		return errors.Join(applyErr, fmt.Errorf("旧配置已恢复，但恢复运行失败: %w", err))
	}
	return fmt.Errorf("候选配置应用失败，已恢复原配置和进程: %w", applyErr)
}

func atomicWrite(path string, raw []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".atomic-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = fileutil.Rename(name, path); err != nil {
		return err
	}
	return fileutil.SyncDir(filepath.Dir(path))
}

func (pm *ProcessManager) healthy() error {
	raw, err := os.ReadFile(pm.configPath)
	if err != nil {
		return err
	}
	var cfg struct {
		Experimental struct {
			Clash struct {
				Controller string `json:"external_controller"`
				Secret     string `json:"secret"`
			} `json:"clash_api"`
		} `json:"experimental"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	endpoint := ""
	if controller := cfg.Experimental.Clash.Controller; controller != "" {
		host, port, err := net.SplitHostPort(controller)
		if err != nil {
			return fmt.Errorf("Clash API 地址格式错误")
		}
		ip := net.ParseIP(host)
		if host != "" && host != "localhost" && (ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified())) {
			return fmt.Errorf("健康检查仅允许本地 Clash API")
		}
		if host == "" || host == "0.0.0.0" {
			host = "127.0.0.1"
		}
		if host == "::" {
			host = "::1"
		}
		endpoint = "http://" + net.JoinHostPort(host, port) + "/version"
	}
	client := &http.Client{Timeout: 250 * time.Millisecond, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	start := time.Now()
	deadline := start.Add(pm.healthTimeout)
	for time.Now().Before(deadline) {
		if !pm.running() {
			return pm.exitError()
		}
		ready := endpoint == ""
		if endpoint != "" {
			req, _ := http.NewRequest(http.MethodGet, endpoint, nil)
			if cfg.Experimental.Clash.Secret != "" {
				req.Header.Set("Authorization", "Bearer "+cfg.Experimental.Clash.Secret)
			}
			resp, err := client.Do(req)
			if err == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				var v struct {
					Version string `json:"version"`
				}
				ready = resp.StatusCode == http.StatusOK && json.Unmarshal(body, &v) == nil && v.Version != ""
			}
		}
		if ready && time.Since(start) >= pm.healthWindow {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("sing-box 健康检查超时")
}

// exitError 附带内核自己的 FATAL 原因。日志由独立转发器写入，先等它排空管道。
func (pm *ProcessManager) exitError() error {
	err := errors.New("sing-box 未能持续运行")
	if pm.relayDone != nil {
		select {
		case <-pm.relayDone:
		case <-time.After(2 * time.Second):
		}
	}
	f, openErr := os.Open(filepath.Join(pm.dataDir, "logs", "singbox.log"))
	if openErr != nil {
		return err
	}
	defer f.Close()
	info, statErr := f.Stat()
	if statErr != nil {
		return err
	}
	// 只读取本次启动之后的内容，避免误报历史错误；日志被轮转或清空时从头读取。
	offset := pm.logStart
	if info.Size() < offset {
		offset = 0
	}
	const window = 64 << 10
	offset = max(offset, info.Size()-window)
	raw, readErr := io.ReadAll(io.NewSectionReader(f, offset, window))
	if readErr != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		at := strings.Index(lines[i], "FATAL")
		if at < 0 {
			continue
		}
		// 转发器写入时已按配置密钥脱敏；这里再次执行通用脱敏并限制长度。
		detail := []rune(strings.TrimSpace(logger.Redact(lines[i][at:])))
		if len(detail) > 1024 {
			detail = detail[:1024]
		}
		return fmt.Errorf("%w: %s", err, string(detail))
	}
	return err
}

func configRedactor(raw []byte) func(string) string {
	var config any
	_ = json.Unmarshal(raw, &config)
	var secrets []string
	var visit func(any)
	visit = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for key, child := range v {
				if logger.SensitiveKey(key) {
					if s, ok := child.(string); ok && s != "" {
						secrets = append(secrets, s)
					}
				}
				visit(child)
			}
		case []any:
			for _, child := range v {
				visit(child)
			}
		}
	}
	visit(config)
	// 节点多时密钥可达数千个；预先构建单次扫描的替换器，避免每行逐个替换和序列化。
	seen := make(map[string]bool, len(secrets))
	var pairs []string
	add := func(old, replacement string) {
		if !seen[old] {
			seen[old] = true
			pairs = append(pairs, old, replacement)
		}
	}
	// 较长的密钥优先，包含关系的密钥不会只被替换一部分。
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		quoted, _ := json.Marshal(secret)
		if string(quoted) != `"`+secret+`"` {
			add(string(quoted), `"[REDACTED]"`)
		}
	}
	for _, secret := range secrets {
		add(secret, "[REDACTED]")
	}
	if len(pairs) == 0 {
		return func(line string) string { return line }
	}
	return strings.NewReplacer(pairs...).Replace
}

func (pm *ProcessManager) Version() (string, error) {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	var key versionKey
	if info, err := os.Stat(pm.singboxPath); err == nil {
		key = versionKey{path: pm.singboxPath, size: info.Size(), modTime: info.ModTime().UnixNano()}
		pm.versionMu.Lock()
		cached, out := pm.versionKey, pm.versionOut
		pm.versionMu.Unlock()
		if cached == key {
			return out, nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, pm.singboxPath, "version").Output()
	// 只缓存成功结果，超时等临时失败下次仍会重试。
	if err == nil && key.path != "" {
		pm.versionMu.Lock()
		pm.versionKey, pm.versionOut = key, string(out)
		pm.versionMu.Unlock()
	}
	return string(out), err
}

// InstallKernel 供 kernel.Manager 的安装 hook 使用，与配置事务串行。
func (pm *ProcessManager) InstallKernel(candidate string) error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	if pm.tunSession != nil && pm.running() && pm.currentIdentity().DesktopTun {
		return fmt.Errorf("请先停止已授权的 TUN 内核，更新内核后重新授权")
	}
	if pm.running() && !pm.expected(pm.currentIdentity()) {
		return fmt.Errorf("实例路径已变更，请先停止原实例后再更新内核")
	}
	if err := kernel.ValidateBinary(candidate); err != nil {
		return err
	}
	if _, err := os.Stat(pm.configPath); err == nil {
		if err := pm.checkPath(candidate, pm.configPath); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	wasRunning := pm.running()
	capsBefore := kernel.HasFileCapability(pm.singboxPath)
	if wasRunning {
		if err := pm.stop(); err != nil {
			return err
		}
	}
	rollback, err := kernel.ReplaceBinary(candidate, pm.singboxPath)
	if err != nil {
		if wasRunning {
			recovery := pm.start()
			if recovery == nil {
				recovery = pm.healthy()
			}
			return errors.Join(err, recovery)
		}
		return err
	}
	// setcap 的 TUN 权限属于文件本身：新内核没能保留时不能按带 tun 的配置启动，
	// 否则健康检查失败会以“新内核未通过检查”的形式误导用户。
	if capsBefore && !kernel.HasFileCapability(pm.singboxPath) {
		restoreErr := rollback()
		recovery := error(nil)
		if wasRunning {
			recovery = pm.start()
			if recovery == nil {
				recovery = pm.healthy()
			}
		}
		return errors.Join(fmt.Errorf("新内核未能保留 CAP_NET_ADMIN 文件能力，已恢复旧内核；请以 root 运行更新，或更新后执行 %s", kernel.SetcapHint(pm.singboxPath)), restoreErr, recovery)
	}
	if pm.tunSession != nil {
		pm.tunSession.close()
		pm.tunSession = nil
	}
	if !wasRunning {
		return nil
	}
	if err = pm.start(); err == nil {
		err = pm.healthy()
	}
	if err == nil {
		return nil
	}
	if stopErr := pm.stop(); stopErr != nil {
		return errors.Join(err, stopErr)
	}
	if restoreErr := rollback(); restoreErr != nil {
		return errors.Join(err, fmt.Errorf("恢复内核失败: %w", restoreErr))
	}
	recovery := pm.start()
	if recovery == nil {
		recovery = pm.healthy()
	}
	if recovery != nil {
		return errors.Join(err, fmt.Errorf("内核已恢复但启动失败: %w", recovery))
	}
	return fmt.Errorf("新内核未通过健康检查，已恢复旧内核: %w", err)
}

// relayLockTimeout 等待旧转发器释放锁：管理器重启时旧内核可能仍在收尾，几秒内退不干净。
// relayReadyTimeout 必须大于锁等待，父进程才能读到转发器给出的失败原因而不是先超时。
const (
	relayLockTimeout  = 5 * time.Second
	relayReadyTimeout = 8 * time.Second
)

// RunLogRelay 仅供主程序固定内部模式调用。独立进程持有管道读端，使管理器退出不触发内核 SIGPIPE。
// 转发器不接受命令；配置、日志均限制在同一数据目录，stdin EOF 后自动退出。
// 就绪前失败时把原因写回 stdout 就绪管道（首字节 0 + 说明），否则父进程只能看到 EOF。
func RunLogRelay(dataDir, configPath string) (runErr error) {
	reported := false
	defer func() {
		if runErr != nil && !reported {
			_, _ = os.Stdout.Write(append([]byte{0}, []byte(runErr.Error())...))
		}
	}()
	dataDir = absolutePath(dataDir)
	configPath = absolutePath(configPath)
	rel, err := filepath.Rel(dataDir, configPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("日志配置不属于数据目录")
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return err
	}
	redact := configRedactor(raw)
	f, err := openLockFile(filepath.Join(dataDir, "singbox-relay.lock"))
	if err != nil {
		return err
	}
	defer f.Close()
	deadline := time.Now().Add(relayLockTimeout)
	for {
		err = tryLock(f)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("旧日志转发器尚未结束")
		}
		time.Sleep(20 * time.Millisecond)
	}
	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return err
	}
	logFile, err := logger.NewLogger(filepath.Join(logDir, "singbox.log"), "")
	if err != nil {
		return err
	}
	defer logFile.Close()
	if err := os.Chmod(filepath.Join(logDir, "singbox.log"), 0600); err != nil {
		return err
	}
	_, err = os.Stdout.Write([]byte{1})
	reported = true
	if err != nil {
		return err
	}
	os.Stdout.Close()
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	for scanner.Scan() {
		// WriteRaw 内部已执行通用脱敏，这里只追加配置密钥替换。
		logFile.WriteRaw(redact(scanner.Text()))
	}
	// 超长日志行不应堵塞内核 stdout：丢弃剩余输入直到内核退出。
	if err := scanner.Err(); err != nil {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return fmt.Errorf("日志行超出限制")
	}
	return nil
}

func (pm *ProcessManager) startLogRelay() (*os.File, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	input, output, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		input.Close()
		output.Close()
		return nil, err
	}
	relay := exec.Command(executable, "--internal-log-relay", pm.dataDir, pm.configPath)
	relay.Dir = pm.dataDir
	relay.Stdin = input
	relay.Stdout = readyWrite
	detachProcess(relay)
	err = relay.Start()
	input.Close()
	readyWrite.Close()
	if err != nil {
		readyRead.Close()
		output.Close()
		return nil, err
	}
	done := make(chan struct{})
	pm.relayDone = done
	go func() { _ = relay.Wait(); close(done) }()
	defer readyRead.Close()
	ready := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := io.ReadFull(readyRead, b[:])
		switch {
		case err == nil && b[0] == 1:
			ready <- nil
		case err == nil && b[0] == 0:
			// 就绪前失败会附上原因；读到 EOF 再返回，避免只留给用户一个笼统的 EOF。
			msg, _ := io.ReadAll(io.LimitReader(readyRead, 4096))
			ready <- fmt.Errorf("日志转发器启动失败: %s", strings.TrimSpace(string(msg)))
		case err == nil:
			ready <- fmt.Errorf("日志转发器应答无效")
		default:
			ready <- fmt.Errorf("日志转发器未就绪: %w", err)
		}
	}()
	select {
	case err := <-ready:
		if err != nil {
			output.Close()
			return nil, err
		}
		return output, nil
	case <-time.After(relayReadyTimeout):
		output.Close()
		return nil, fmt.Errorf("日志转发器就绪超时")
	}
}

// JailAvailable 仅 Linux 桌面应用提供 jail 功能。
func (pm *ProcessManager) JailAvailable() bool {
	return pm.desktop && JailSupported() == nil
}

// SetJailEnabled 记录开关；实际持有者由 EnsureJail 创建或停止。
func (pm *ProcessManager) SetJailEnabled(enabled bool) {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	pm.jailEnabled = enabled && pm.JailAvailable()
}

// JailEnabled 返回当前生效的开关。
func (pm *ProcessManager) JailEnabled() bool {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	return pm.jailEnabled
}

// EnsureJail 按开关对账：开启时创建持有者并写 pid 文件，关闭时停持有者并清理 pid 文件。
// 非 Linux 桌面既不构造持有者，也不碰 per-uid 的 pid 文件。
func (pm *ProcessManager) EnsureJail() error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	return pm.ensureJailLocked()
}

func (pm *ProcessManager) ensureJailLocked() error {
	if pm.jailEnabled {
		if pm.jail == nil {
			pm.jail = NewJailNetns()
		}
		return pm.jail.Start()
	}
	if !pm.jailPlatform() {
		return nil
	}
	if pm.jail == nil {
		pm.jail = NewJailNetns()
	}
	return pm.jail.Disable()
}

// jailPlatform 表示本进程是 Linux 桌面：只有它才会构造持有者、读写 per-uid 的 jail 文件。
func (pm *ProcessManager) jailPlatform() bool { return pm.desktop && jailPlatformSupported }

// StopJail 停持有者并清理 pid 文件（桌面退出路径调用），不改 disabled 标记：
// 标记反映的是开关设置，sbm 退出不代表用户关掉了功能。
func (pm *ProcessManager) StopJail() error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	pm.jailEnabled = false
	if !pm.jailPlatform() {
		return nil
	}
	if pm.jail == nil {
		pm.jail = NewJailNetns()
	}
	if pm.jail.Pid() > 0 {
		return pm.jail.Stop()
	}
	return pm.jail.CleanupStale()
}

// JailPath 返回持有者的网络命名空间路径；未启用或未就绪时为空。
func (pm *ProcessManager) JailPath() string {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	if !pm.jailEnabled || pm.jail == nil {
		return ""
	}
	return pm.jail.Path()
}

// inspectStarted 读取新启动进程的身份；nsenter 包装时要等它 exec 成 sing-box。
func (pm *ProcessManager) inspectStarted(pid int, waitForExec bool) (processIdentity, error) {
	if !waitForExec {
		return pm.inspect(pid)
	}
	deadline := time.Now().Add(3 * time.Second)
	var lastErr error
	for {
		id, err := pm.inspect(pid)
		switch {
		case err != nil:
			lastErr = err
		case !pm.expected(id):
			lastErr = fmt.Errorf("进程身份与本管理器不符")
		default:
			return id, nil
		}
		if time.Now().After(deadline) {
			return processIdentity{}, lastErr
		}
		time.Sleep(20 * time.Millisecond)
	}
}
