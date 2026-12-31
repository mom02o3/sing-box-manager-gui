package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"github.com/shirou/gopsutil/v3/process"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
	"golang.org/x/sys/windows"
)

var (
	consoleDLL            = windows.NewLazySystemDLL("kernel32.dll")
	attachConsole         = consoleDLL.NewProc("AttachConsole")
	freeConsole           = consoleDLL.NewProc("FreeConsole")
	setConsoleCtrlHandler = consoleDLL.NewProc("SetConsoleCtrlHandler")
)

func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

func (pm *ProcessManager) canRunWindowsTun() bool {
	return pm.desktop && tuncap.DetectDesktop(pm.singboxPath).Available
}

func (pm *ProcessManager) prepareCoreProcess(cmd *exec.Cmd) {
	if pm.canRunWindowsTun() {
		// A private console lets us ask sing-box to release TUN resources
		// through its interrupt handler without showing a console window.
		prepareWindowsTunProcess(cmd)
		return
	}
	detachProcess(cmd)
}

func prepareWindowsTunProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
}

func (pm *ProcessManager) checkPlatformConfig(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return pm.validatePlatformConfig(raw)
}

func (pm *ProcessManager) validatePlatformConfig(raw []byte) error {
	var config struct {
		Inbounds []struct {
			Type string `json:"type"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return fmt.Errorf("读取 Windows 内核配置失败: %w", err)
	}
	// sing-box check does not configure the interface. The desktop startup
	// path obtains its privileges through an elevated token or the helper.
	if pm.desktop {
		return nil
	}
	for _, inbound := range config.Inbounds {
		if inbound.Type == "tun" {
			return fmt.Errorf("Windows 单机版使用 HTTP/SOCKS5 代理，请关闭 TUN 后重新应用配置")
		}
	}
	return nil
}

func processCreationTime(handle windows.Handle) (int64, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return 0, err
	}
	// Keep the complete FILETIME value to distinguish a recycled PID.
	return int64(created.HighDateTime)<<32 | int64(created.LowDateTime), nil
}

func inspectProcess(pid int) (processIdentity, error) {
	if pid <= 0 {
		return processIdentity{}, fmt.Errorf("无效 PID")
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return processIdentity{}, err
	}
	defer windows.CloseHandle(handle)

	p := &process.Process{Pid: int32(pid)}
	cwd, err := p.Cwd()
	if err != nil || !filepath.IsAbs(cwd) {
		return processIdentity{}, fmt.Errorf("无法确认进程工作目录")
	}
	exe, err := p.Exe()
	if err != nil {
		return processIdentity{}, err
	}
	line, err := p.Cmdline()
	if err != nil {
		return processIdentity{}, err
	}
	args, err := windows.DecomposeCommandLine(line)
	if err != nil || len(args) != 4 || args[1] != "run" || args[2] != "-c" || !filepath.IsAbs(args[3]) {
		return processIdentity{}, fmt.Errorf("进程参数不属于此管理器: %w", errForeignProcess)
	}
	created, err := processCreationTime(handle)
	if err != nil {
		return processIdentity{}, err
	}
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return processIdentity{}, fmt.Errorf("进程已退出或无法确认运行状态")
	}
	return processIdentity{PID: pid, Created: created, Executable: absolutePath(exe), Config: absolutePath(args[3]), Directory: absolutePath(cwd)}, nil
}

func (pm *ProcessManager) stopProcess(id processIdentity) error {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(id.PID))
	if err != nil {
		if err == windows.ERROR_INVALID_PARAMETER {
			return nil
		}
		return fmt.Errorf("打开 sing-box 进程失败: %w", err)
	}
	defer windows.CloseHandle(handle)
	created, err := processCreationTime(handle)
	if err != nil {
		return err
	}
	if created != id.Created {
		return fmt.Errorf("进程身份已改变，拒绝终止")
	}
	if pm.canRunWindowsTun() && interruptCore(handle, uint32(id.PID)) {
		return nil
	}
	if err := windows.TerminateProcess(handle, 0); err != nil {
		if state, _ := windows.WaitForSingleObject(handle, 0); state != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("终止 sing-box 失败: %w", err)
		}
	}
	state, err := windows.WaitForSingleObject(handle, 3000)
	if err != nil {
		return err
	}
	if state != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("sing-box 停止超时")
	}
	return nil
}

// stopStrayCores 在 Windows 桌面由 Job Object（关闭句柄即终止内核）与身份文件恢复兜底，
// 不额外扫描进程，避免误杀其他用户的内核。
func (pm *ProcessManager) stopStrayCores() {}

func interruptCore(handle windows.Handle, pid uint32) bool {
	attached, _, _ := attachConsole.Call(uintptr(pid))
	if attached == 0 {
		return false
	}
	defer freeConsole.Call()
	// Ignore the same Ctrl+C event in the manager while attached.
	ignored, _, _ := setConsoleCtrlHandler.Call(0, 1)
	if ignored == 0 || windows.GenerateConsoleCtrlEvent(windows.CTRL_C_EVENT, 0) != nil {
		return false
	}
	state, err := windows.WaitForSingleObject(handle, 5000)
	return err == nil && state == windows.WAIT_OBJECT_0
}

// adoptCoreProcess 把刚启动的内核放进“关闭句柄即终止”的 Job Object（4.1，仅桌面模式）。
// TUN runner 自己管理 Job Object，因此只有不走 helper 的启动路径会走到这里。
func (pm *ProcessManager) adoptCoreProcess(cmd *exec.Cmd) error {
	if !pm.desktop {
		return nil
	}
	job, err := newKillOnCloseJob()
	if err != nil {
		return err
	}
	var assignErr error
	handleErr := cmd.Process.WithHandle(func(handle uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(handle))
	})
	if handleErr != nil || assignErr != nil {
		windows.CloseHandle(job)
		if handleErr != nil {
			return handleErr
		}
		return assignErr
	}
	pm.mu.Lock()
	if pm.coreJob != 0 {
		windows.CloseHandle(windows.Handle(pm.coreJob))
	}
	pm.coreJob = uintptr(job)
	pm.mu.Unlock()
	return nil
}

// closeCoreJob 关闭 Job Object 句柄；句柄关闭会终止仍在运行的内核。
func (pm *ProcessManager) closeCoreJob() {
	pm.mu.Lock()
	job := pm.coreJob
	pm.coreJob = 0
	pm.mu.Unlock()
	if job != 0 {
		windows.CloseHandle(windows.Handle(job))
	}
}

// newKillOnCloseJob 创建带 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE 的 Job Object。
func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// processAlive 只判断 PID 是否仍存在；对无权限打开的进程（拒绝访问）同样视为存活。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(handle)
	state, err := windows.WaitForSingleObject(handle, 0)
	return err != nil || state != windows.WAIT_OBJECT_0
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

// terminateTunCore 用当前权限终止 TUN 内核；管理员权限的内核会返回拒绝访问，
// 由授权助手（Job Object）或提权兜底处理。
func terminateTunCore(pid int) error {
	if pid <= 0 {
		return nil
	}
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_FOUND) {
			return nil
		}
		return err
	}
	defer windows.CloseHandle(handle)
	if err := windows.TerminateProcess(handle, 0); err != nil {
		return err
	}
	if _, err := windows.WaitForSingleObject(handle, 3000); err != nil {
		return err
	}
	return nil
}
