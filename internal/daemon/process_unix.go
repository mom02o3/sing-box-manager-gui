//go:build !windows

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v3/process"
	"github.com/xiaobei/singbox-manager/internal/logger"
)

func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func (pm *ProcessManager) checkPlatformConfig(string) error { return nil }

func (pm *ProcessManager) validatePlatformConfig([]byte) error { return nil }

func (pm *ProcessManager) prepareCoreProcess(cmd *exec.Cmd) {
	detachProcess(cmd)
	pm.applyCorePdeathsig(cmd)
}

// adoptCoreProcess 与 closeCoreJob 在 Unix 上不需要 Job Object。
func (pm *ProcessManager) adoptCoreProcess(*exec.Cmd) error { return nil }

func (pm *ProcessManager) closeCoreJob() {}

func inspectProcess(pid int) (processIdentity, error) {
	if pid <= 0 {
		return processIdentity{}, fmt.Errorf("无效 PID")
	}
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return processIdentity{}, err
	}
	cwd, err := p.Cwd()
	var exe string
	var args []string
	if err != nil && runtime.GOOS == "darwin" {
		// 官方发布使用 no-cgo，gopsutil 在此构建下没有 Cwd 实现。
		exe, cwd, args, err = inspectDarwinWithoutCGO(pid)
	} else if err == nil {
		exe, err = p.Exe()
		if err == nil {
			args, err = p.CmdlineSlice()
		}
	}
	if err != nil {
		return processIdentity{}, inspectUnreadableProcess(pid, err)
	}
	created, err := p.CreateTime()
	if err != nil || created <= 0 {
		return processIdentity{}, fmt.Errorf("无法读取进程启动时间")
	}
	// 仅识别管理器启动的精确参数；不接管 config-directory 或多个配置的实例。
	if len(args) != 4 || args[1] != "run" || args[2] != "-c" {
		return processIdentity{}, fmt.Errorf("进程参数不属于此管理器: %w", errForeignProcess)
	}
	cfg := args[3]
	if !filepath.IsAbs(cfg) {
		cfg = filepath.Join(cwd, cfg)
	}
	return processIdentity{PID: pid, Created: created, Executable: absolutePath(exe), Config: absolutePath(cfg), Directory: absolutePath(cwd)}, nil
}

func inspectDarwinWithoutCGO(pid int) (string, string, []string, error) {
	// 两次调用各有自己的超时：机器刚唤醒或负载高时 lsof 可能接近上限，
	// 共用同一个截止时间会把后续的 ps 也判成失败。
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd,txt", "-Ffn").Output()
	if err != nil {
		return "", "", nil, err
	}
	var exe, cwd, fd string
	for _, line := range strings.Split(string(raw), "\n") {
		if len(line) < 2 {
			continue
		}
		if line[0] == 'f' {
			fd = line[1:]
		}
		if line[0] == 'n' && fd == "cwd" {
			cwd = line[1:]
		}
		if line[0] == 'n' && fd == "txt" && exe == "" {
			exe = line[1:]
		}
	}
	if exe == "" || cwd == "" {
		return "", "", nil, fmt.Errorf("无法确认进程可执行文件和工作目录")
	}
	psCtx, psCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer psCancel()
	raw, err = exec.CommandContext(psCtx, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return "", "", nil, err
	}
	command := strings.TrimSpace(string(raw))
	prefix := exe + " run -c "
	if !strings.HasPrefix(command, prefix) {
		return "", "", nil, fmt.Errorf("进程命令不属于此实例: %w", errForeignProcess)
	}
	return exe, cwd, []string{exe, "run", "-c", strings.TrimPrefix(command, prefix)}, nil
}

func (pm *ProcessManager) signal(id processIdentity, signal syscall.Signal) error {
	proc, err := os.FindProcess(id.PID)
	if err != nil {
		return err
	}
	defer proc.Release()
	switch pm.probeFresh(id) {
	case processOwned:
	case processGone:
		return fmt.Errorf("进程身份已改变，拒绝发送信号")
	default:
		return fmt.Errorf("暂时无法核实进程身份（PID %d），拒绝发送信号，请稍后重试", id.PID)
	}
	return proc.Signal(signal)
}

func (pm *ProcessManager) stopProcess(id processIdentity) error {
	if err := pm.signal(id, syscall.SIGTERM); err != nil {
		return fmt.Errorf("停止 sing-box 失败: %w", err)
	}
	if waitProcessGone(pm, id, 3*time.Second) {
		return nil
	}
	if err := pm.signal(id, syscall.SIGKILL); err != nil {
		return fmt.Errorf("终止 sing-box 失败: %w", err)
	}
	if waitProcessGone(pm, id, time.Second) {
		return nil
	}
	return fmt.Errorf("sing-box 停止超时")
}

// waitProcessGone 等待实例退出：PID 消失或确认身份不再匹配才算退出，
// 暂时无法核实（读不到进程信息）不能当作已经停止。
func waitProcessGone(pm *ProcessManager, id processIdentity, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !processAlive(id.PID) || pm.probeFresh(id) == processGone {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// processAlive 只判断 PID 是否仍存在；对其他用户的进程（EPERM）同样视为存活。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func waitProcessExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if !processAlive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// terminateTunCore 用当前权限直接终止 TUN 内核。Linux 助手以请求用户身份运行内核，
// 这里通常成功；macOS 的 root 内核返回 EPERM，交给提权兜底。
func terminateTunCore(pid int) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
	if waitProcessExit(pid, 3*time.Second) {
		return nil
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	if waitProcessExit(pid, 2*time.Second) {
		return nil
	}
	return fmt.Errorf("进程 %d 未响应终止信号", pid)
}

// inspectUnreadableProcess 把“读不到 /proc/<pid>/{cwd,exe}”归类成 errCoreNotInspectable：
// exec 时获得文件能力（AT_SECURE）的进程不可 dump，同用户读不到它的工作目录与可执行文件，
// 这不是重试能解决的权限问题。其它错误原样返回，仍按普通失败处理。
func inspectUnreadableProcess(pid int, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("无法读取进程 %d 的工作目录或可执行文件（%v）：%w", pid, err, errCoreNotInspectable)
	}
	return err
}

// findStrayCores 找出命令行属于本管理器实例、但当前未被追踪的内核。
// macOS 无 cgo 时没有可用的进程枚举，先用 ps 粗筛，再由 inspectProcess + expected
// 精确核实（只认完全一致的参数、可执行文件和目录），避免误认别的数据目录的实例。
func (pm *ProcessManager) findStrayCores() []processIdentity {
	ps, err := exec.LookPath("ps")
	if err != nil {
		return nil
	}
	out, err := exec.Command(ps, "-axo", "pid=,command=").Output()
	if err != nil {
		return nil
	}
	needle := filepath.Base(pm.singboxPath) + " run -c "
	self := os.Getpid()
	var found []processIdentity
	for _, line := range strings.Split(string(out), "\n") {
		pidText, command, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !strings.Contains(command, needle) {
			continue
		}
		pid, err := strconv.Atoi(pidText)
		if err != nil || pid <= 1 || pid == self {
			continue
		}
		id, err := pm.inspect(pid)
		if err != nil || !pm.expected(id) {
			continue
		}
		found = append(found, id)
	}
	return found
}

// stopStrayCores 在桌面模式启动时回收未被追踪的受管内核：身份文件可能因旧版本失联被删掉，
// 进程却仍在转发流量，不处理就会重现“失去控制权”，新会话启动时也会抢不到日志转发器锁。
func (pm *ProcessManager) stopStrayCores() {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	// 已恢复出身份（含遗留 TUN 内核）交给正常关闭路径，不能在这里停掉。
	if pm.currentIdentity().PID != 0 {
		return
	}
	for _, id := range pm.findStrayCores() {
		logger.Printf("发现未受追踪的受管 sing-box（PID %d），正在停止", id.PID)
		if err := pm.stopProcess(id); err != nil {
			logger.Printf("停止遗留 sing-box（PID %d）失败: %v", id.PID, err)
			continue
		}
		pm.removeIdentityFile(id.PID)
	}
}

// removeIdentityFile 只删除仍指向该 PID 的身份文件，避免误删别的配置实例留下的记录。
func (pm *ProcessManager) removeIdentityFile(pid int) {
	raw, err := os.ReadFile(pm.pidFile)
	if err != nil {
		return
	}
	var saved processIdentity
	if json.Unmarshal(raw, &saved) != nil {
		saved.PID, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
	}
	if saved.PID == pid {
		if err := os.Remove(pm.pidFile); err != nil && !os.IsNotExist(err) {
			logger.Printf("删除遗留实例的身份文件失败: %v", err)
		}
	}
}
