//go:build linux

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xiaobei/singbox-manager/internal/logger"
)

const jailPidFileVersion = 1

const jailPlatformSupported = true

// jailDisabledMarker 是 jail-run 用来区分“已在桌面应用中关闭”和“sbm 未运行”的标记。
func jailDisabledMarker() string { return filepath.Join(jailRuntimeDir(), "sbm-jail.disabled") }

// jailRuntimeDir 与 jail-run 的约定一致：优先 $XDG_RUNTIME_DIR，否则 /run/user/<uid>。
func jailRuntimeDir() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return dir
	}
	return filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
}

// JailPidFile 返回 jail-run 读取的 pid 文件路径（per-uid，不区分数据目录）。
func JailPidFile() string { return filepath.Join(jailRuntimeDir(), "sbm-jail.pid") }

type jailPidRecord struct {
	Version   int    `json:"version"`
	HolderPID int    `json:"holder_pid"`
	SbmPID    int    `json:"sbm_pid"`
	Created   int64  `json:"created"`
	Netns     string `json:"netns"`
}

// JailNetns 持有 jail 的用户命名空间与网络命名空间，生命周期跟随 sbm 进程。
// 只有 Linux 桌面应用会创建它；其他模式不会构造本类型，因此也不会碰 pid 文件。
type JailNetns struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	pid     int
	path    string
	netns   string
	pidFile string
}

func NewJailNetns() *JailNetns { return &JailNetns{pidFile: JailPidFile()} }

var (
	jailSupportOnce sync.Once
	jailSupportErr  error
)

// JailSupported 探测非特权用户命名空间是否可用；结果缓存，避免每次都拉起子进程。
func JailSupported() error {
	jailSupportOnce.Do(func() { jailSupportErr = probeJailSupport() })
	return jailSupportErr
}

func probeJailSupport() error {
	if _, err := exec.LookPath("unshare"); err != nil {
		return fmt.Errorf("缺少 unshare（util-linux）：%w", err)
	}
	if _, err := exec.LookPath("nsenter"); err != nil {
		return fmt.Errorf("缺少 nsenter（util-linux）：%w", err)
	}
	output, err := exec.Command("unshare", "--user", "--map-root-user", "--net", "--", "true").CombinedOutput()
	if err != nil {
		return fmt.Errorf("当前系统不允许非特权用户命名空间：%v：%s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// Start 对账 pid 文件并创建新的持有者；本进程已经持有时直接返回。
func (j *JailNetns) Start() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.pid > 0 {
		if jailHolderAlive(j.pid) {
			return nil
		}
		// 持有者意外退出：清掉旧状态后重建，避免调用方拿到一个已死的 pid。
		logger.Printf("jail：持有者 %d 已退出，重新创建", j.pid)
		j.cmd, j.pid, j.path, j.netns = nil, 0, "", ""
	}
	if err := JailSupported(); err != nil {
		return err
	}
	if err := j.reconcileLocked(); err != nil {
		return err
	}

	// 看门狗：sbm 进程消失就退出，轮询间隔 0.2 秒，避免 sbm 崩溃后留下孤儿持有者。
	script := fmt.Sprintf("while kill -0 %d 2>/dev/null; do sleep 0.2; done", os.Getpid())
	cmd := exec.Command("unshare", "--user", "--map-root-user", "--net", "--", "sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// 桌面模式把 stdout 用作启动握手管道，持有者的输出不能写进去。
	cmd.Stdout = nil
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 jail 持有者失败：%w", err)
	}
	pid := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()

	netns, err := waitJailHolder(pid)
	if err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	record := jailPidRecord{
		Version:   jailPidFileVersion,
		HolderPID: pid,
		SbmPID:    os.Getpid(),
		Created:   time.Now().UnixNano(),
		Netns:     netns,
	}
	raw, err := json.Marshal(record)
	if err != nil {
		_ = cmd.Process.Kill()
		return err
	}
	if err := atomicWrite(j.pidFile, raw, 0600); err != nil {
		_ = cmd.Process.Kill()
		return fmt.Errorf("写 jail pid 文件失败：%w", err)
	}

	j.cmd, j.pid, j.path, j.netns = cmd, pid, fmt.Sprintf("/proc/%d/ns/net", pid), netns
	// 开关打开后清掉 disabled 标记；失败不影响使用（jail-run 先读 pid 文件）。
	if err := j.setDisabledLocked(false); err != nil {
		logger.Printf("jail：删除 disabled 标记失败：%v", err)
	}

	logger.Printf("jail 持有者已启动：pid=%d netns=%s", pid, netns)
	return nil
}

// reconcileLocked 清理上一任留下的 pid 文件；返回错误表示 pid 文件被另一个仍在运行的实例占用。
// 只有能确认持有者由本应用创建（JSON 记录且持有者存活）时才终止它；
// 无法确认归属（旧格式、sing-box 自带的 unshare 持有者等）时保持不动。
func (j *JailNetns) reconcileLocked() error {
	raw, err := os.ReadFile(j.pidFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var record jailPidRecord
	if json.Unmarshal(raw, &record) != nil || record.Version != jailPidFileVersion || record.HolderPID <= 0 {
		logger.Printf("jail：pid 文件不是本应用写的，保持不动")
		return nil
	}
	if !jailHolderAlive(record.HolderPID) {
		if err := os.Remove(j.pidFile); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if record.SbmPID != os.Getpid() && jailHolderAlive(record.SbmPID) {
		return fmt.Errorf("jail pid 文件属于仍在运行的另一个实例（sbm pid %d），请先退出该实例", record.SbmPID)
	}
	// 终止前确认它确实是本应用的持有者：命名空间与记录一致，且 uid_map 把当前 uid 映射为 0。
	// pid 文件是 per-uid 的，不能只凭记录里的 pid 就杀掉一个可能已被复用的进程。
	current, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", record.HolderPID))
	if err != nil || (record.Netns != "" && current != record.Netns) || !jailHolderMapsRoot(record.HolderPID) {
		logger.Printf("jail：pid 文件记录的持有者 %d 与本应用的持有者不符，只删除文件", record.HolderPID)
		if err := os.Remove(j.pidFile); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	// 本进程上一任，或上一任 sbm 已退出但持有者还在（看门狗还没轮到）：终止它，避免留下孤儿。
	if err := syscall.Kill(record.HolderPID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		logger.Printf("jail：终止上一任持有者失败：%v", err)
	}
	if err := os.Remove(j.pidFile); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Stop 终止持有者并删除 pid 文件。
func (j *JailNetns) Stop() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stopLocked()
}

func (j *JailNetns) stopLocked() error {
	var errs []error
	if j.cmd != nil && j.cmd.Process != nil {
		if err := j.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			errs = append(errs, err)
		}
	}
	j.cmd, j.pid, j.path, j.netns = nil, 0, "", ""
	if err := os.Remove(j.pidFile); err != nil && !os.IsNotExist(err) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// CleanupStale 清理 pid 文件：只删除本进程写入的或持有者已消失的，
// 其他实例仍在使用的 pid 文件保持不动。
func (j *JailNetns) CleanupStale() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.cleanupStaleLocked()
}

func (j *JailNetns) cleanupStaleLocked() error {
	raw, err := os.ReadFile(j.pidFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var record jailPidRecord
	if json.Unmarshal(raw, &record) != nil || record.Version != jailPidFileVersion || record.HolderPID <= 0 {
		// 旧格式或 sing-box 自带 unshare 写的 pid 文件不是本应用的，保持不动。
		logger.Printf("jail：pid 文件不是本应用写的，保持不动")
		return nil
	}
	if record.SbmPID != os.Getpid() && jailHolderAlive(record.HolderPID) {
		logger.Printf("jail：pid 文件属于仍在运行的其他实例，保持不动")
		return nil
	}
	if err := os.Remove(j.pidFile); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Disable 在开关关闭时调用：停掉本进程创建的持有者、清理 pid 文件，并写 disabled 标记，
// 让 jail-run 能区分“已在桌面应用中关闭”和“sbm 未运行”。
func (j *JailNetns) Disable() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.cmd != nil {
		if err := j.stopLocked(); err != nil {
			return err
		}
	} else if err := j.cleanupStaleLocked(); err != nil {
		return err
	}
	return j.setDisabledLocked(true)
}

// SetDisabled 写或删除 disabled 标记。
func (j *JailNetns) SetDisabled(disabled bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.setDisabledLocked(disabled)
}

func (j *JailNetns) setDisabledLocked(disabled bool) error {
	marker := jailDisabledMarker()
	if !disabled {
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return atomicWrite(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0600)
}

func jailHolderAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func (j *JailNetns) Pid() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.pid
}

// Path 返回持有者的网络命名空间路径（/proc/<pid>/ns/net），未持有时为空。
func (j *JailNetns) Path() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.path
}

func (j *JailNetns) Netns() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.netns
}

// Running 报告持有者是否仍在运行（会实际探测进程）。
func (j *JailNetns) Running() bool {
	pid := j.Pid()
	return pid > 0 && jailHolderAlive(pid)
}

// waitJailHolder 等持有者就绪：命名空间可读，且 uid_map 把当前 uid 映射为 0。
func waitJailHolder(pid int) (string, error) {
	path := fmt.Sprintf("/proc/%d/ns/net", pid)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if target, err := os.Readlink(path); err == nil && jailHolderMapsRoot(pid) {
			return target, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("jail 持有者未就绪（%s）", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func jailHolderMapsRoot(pid int) bool {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/uid_map", pid))
	if err != nil {
		return false
	}
	self := uint64(os.Getuid())
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		inner, err1 := strconv.ParseUint(fields[0], 10, 64)
		outer, err2 := strconv.ParseUint(fields[1], 10, 64)
		count, err3 := strconv.ParseUint(fields[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		if inner == 0 && outer == self && count >= 1 {
			return true
		}
	}
	return false
}
