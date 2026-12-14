package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const maxWindowsTunBinary = 512 << 20

func desktopTunAuthorizationAvailable() bool { return true }

type windowsTunSession struct {
	mu        sync.Mutex
	closeOnce sync.Once
	conn      *os.File
	helper    windows.Handle
	peer      uint32
}

func authorizeDesktopTun(ctx context.Context, kernel, _ string) (desktopTunSession, error) {
	input, err := os.Open(kernel)
	if err != nil {
		return nil, fmt.Errorf("请先安装 sing-box 内核: %w", err)
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	if !info.Mode().IsRegular() || size <= 0 || size > maxWindowsTunBinary {
		return nil, fmt.Errorf("无效的 sing-box 内核文件")
	}
	hash := sha256.New()
	if _, err := io.CopyN(hash, input, size); err != nil {
		return nil, err
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	listener, err := listenTunPipe()
	if err != nil {
		return nil, err
	}
	defer listener.close()

	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	helper, err := launchWindowsTunHelper(ctx, executable, listener.name, hex.EncodeToString(hash.Sum(nil)))
	if err != nil {
		return nil, err
	}
	// Keep the process object alive while its PID authenticates both pipes.
	session := &windowsTunSession{helper: helper}
	if session.peer, err = windows.GetProcessId(helper); err != nil {
		session.close()
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	session.conn, err = listener.accept(ctx, session.peer)
	if err != nil {
		session.close()
		return nil, fmt.Errorf("无法连接已授权的 TUN 助手: %w", err)
	}
	deadline, _ := ctx.Deadline()
	if err := sendWindowsTunKernel(session.conn, input, size, deadline); err != nil {
		session.close()
		return nil, fmt.Errorf("无法初始化已授权的 TUN 内核: %w", err)
	}
	return session, nil
}

func sendWindowsTunKernel(conn *os.File, input io.Reader, size int64, deadline time.Time) error {
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	if err := binary.Write(conn, binary.BigEndian, uint32(size)); err != nil {
		return err
	}
	if _, err := io.CopyN(conn, input, size); err != nil {
		return err
	}
	_, err := readWindowsTunPID(conn)
	return err
}

func launchWindowsTunHelper(ctx context.Context, executable, pipeName, digest string) (windows.Handle, error) {
	type result struct {
		handle windows.Handle
		err    error
	}
	launched := make(chan result)
	go func() {
		handle, err := runElevatedWindowsTun(executable, pipeName, digest)
		select {
		case launched <- result{handle, err}:
		case <-ctx.Done():
			if handle != 0 {
				_ = windows.CloseHandle(handle)
			}
		}
	}()
	select {
	case result := <-launched:
		return result.handle, result.err
	case <-ctx.Done():
		return 0, fmt.Errorf("Windows 授权请求已结束: %w", ctx.Err())
	}
}

// SHELLEXECUTEINFOW, including the process handle requested by SEE_MASK_NOCLOSEPROCESS.
type tunShellExecuteInfo struct {
	Size, Mask            uint32
	Window                windows.Handle
	Verb, File            *uint16
	Parameters, Directory *uint16
	Show                  int32
	Instance              windows.Handle
	IDList                uintptr
	Class                 *uint16
	ClassKey              windows.Handle
	HotKey                uint32
	Icon, Process         windows.Handle
}

var shellExecuteTun = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

func runElevatedWindowsTun(executable, pipeName, digest string) (windows.Handle, error) {
	file, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return 0, err
	}
	parameters := "--internal-desktop-tun " + windows.EscapeArg(pipeName) + " " + digest + " " + strconv.Itoa(os.Getpid())
	info := tunShellExecuteInfo{
		Mask: 0x00000040 | 0x00000100 | 0x00000400, // NOCLOSEPROCESS | NOASYNC | FLAG_NO_UI
		Verb: windows.StringToUTF16Ptr("runas"), File: file,
		Parameters: windows.StringToUTF16Ptr(parameters),
		Directory:  windows.StringToUTF16Ptr(filepath.Dir(executable)), Show: windows.SW_HIDE,
	}
	info.Size = uint32(unsafe.Sizeof(info))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)
	if err != nil && !errors.Is(err, syscall.Errno(windows.S_FALSE)) {
		return 0, fmt.Errorf("无法初始化 Windows 授权: %w", err)
	}
	defer windows.CoUninitialize()
	ok, _, err := shellExecuteTun.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return 0, fmt.Errorf("已取消 Windows 管理员授权")
		}
		return 0, fmt.Errorf("无法启动 Windows TUN 助手: %w", err)
	}
	if info.Process == 0 {
		return 0, fmt.Errorf("Windows 未返回 TUN 助手的进程句柄")
	}
	return info.Process, nil
}

func readWindowsTunPID(conn io.Reader) (int, error) {
	result, err := readTunFrame(conn, 4096)
	if err != nil {
		return -1, err
	}
	return parseWindowsTunPID(result)
}

func parseWindowsTunPID(result []byte) (int, error) {
	pid, err := strconv.Atoi(string(result))
	if err != nil {
		return -1, fmt.Errorf("%s", result)
	}
	return pid, nil
}

func (s *windowsTunSession) start(config []byte, output *os.File) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := s.conn.SetDeadline(deadline); err != nil {
		return -1, err
	}
	listener, err := listenTunPipe()
	if err != nil {
		return -1, err
	}
	defer listener.close()
	logOutput, err := duplicateTunLog(output)
	if err != nil {
		return -1, err
	}
	if err := s.sendStart(listener.name); err != nil {
		logOutput.Close()
		s.close()
		return -1, err
	}
	logInput, err := listener.accept(ctx, s.peer)
	if err != nil {
		logOutput.Close()
		s.close()
		return -1, fmt.Errorf("无法连接已授权内核的日志管道: %w", err)
	}
	go func() {
		defer logInput.Close()
		defer logOutput.Close()
		_, _ = io.Copy(logOutput, logInput)
	}()
	if err := writeTunFrame(s.conn, config); err != nil {
		s.close()
		return -1, err
	}
	return s.readPID()
}

func (s *windowsTunSession) sendStart(name string) error {
	if _, err := s.conn.Write([]byte{tunStart}); err != nil {
		return err
	}
	return writeTunFrame(s.conn, []byte(name))
}

func duplicateTunLog(file *os.File) (*os.File, error) {
	raw, err := file.SyscallConn()
	if err != nil {
		return nil, err
	}
	var handle windows.Handle
	var dupErr error
	process := windows.CurrentProcess()
	if err := raw.Control(func(fd uintptr) {
		dupErr = windows.DuplicateHandle(process, windows.Handle(fd), process, &handle, 0, false, windows.DUPLICATE_SAME_ACCESS)
	}); err != nil {
		return nil, err
	}
	if dupErr != nil {
		return nil, dupErr
	}
	return os.NewFile(uintptr(handle), "sing-box log"), nil
}

func (s *windowsTunSession) request(action byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return -1, err
	}
	if _, err := s.conn.Write([]byte{action}); err != nil {
		s.close()
		return -1, err
	}
	return s.readPID()
}

func (s *windowsTunSession) readPID() (int, error) {
	result, err := readTunFrame(s.conn, 4096)
	if err != nil {
		s.close()
		return -1, err
	}
	return parseWindowsTunPID(result)
}

func (s *windowsTunSession) pid() (int, error) {
	return s.request(tunStat)
}

func (s *windowsTunSession) stop() error {
	_, err := s.request(tunStop)
	return err
}

func (s *windowsTunSession) close() {
	s.closeOnce.Do(func() {
		if s.conn != nil {
			_ = s.conn.Close()
		}
		if s.helper != 0 {
			_ = windows.CloseHandle(s.helper)
		}
	})
}

// stopDesktopTunElevated 在授权会话失效后再次请求 UAC，终止遗留的 TUN 内核。
func stopDesktopTunElevated(_ string, pid int) error {
	if pid <= 1 {
		return fmt.Errorf("无效的 TUN 内核进程")
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return runElevatedWindowsTunStop(executable, pid)
}

func runElevatedWindowsTunStop(executable string, pid int) error {
	file, err := windows.UTF16PtrFromString(executable)
	if err != nil {
		return err
	}
	info := tunShellExecuteInfo{
		Mask: 0x00000040 | 0x00000100 | 0x00000400, // NOCLOSEPROCESS | NOASYNC | FLAG_NO_UI
		Verb: windows.StringToUTF16Ptr("runas"), File: file,
		Parameters: windows.StringToUTF16Ptr("--internal-desktop-tun-stop " + strconv.Itoa(pid)),
		Directory:  windows.StringToUTF16Ptr(filepath.Dir(executable)), Show: windows.SW_HIDE,
	}
	info.Size = uint32(unsafe.Sizeof(info))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED)
	if err != nil && !errors.Is(err, syscall.Errno(windows.S_FALSE)) {
		return fmt.Errorf("无法初始化 Windows 授权: %w", err)
	}
	defer windows.CoUninitialize()
	ok, _, err := shellExecuteTun.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return fmt.Errorf("已取消 Windows 管理员授权")
		}
		return fmt.Errorf("无法启动 Windows TUN 停止助手: %w", err)
	}
	if info.Process == 0 {
		return fmt.Errorf("Windows 未返回停止助手的进程句柄")
	}
	defer windows.CloseHandle(info.Process)
	if _, err := windows.WaitForSingleObject(info.Process, 60000); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.Process, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("管理员助手未能停止 TUN 内核（退出码 %d）", code)
	}
	return nil
}

// RunDesktopTunStopHelper 由 UAC 启动，只终止布局符合授权助手的 sing-box 进程。
func RunDesktopTunStopHelper(args []string) error {
	if len(args) != 1 || !windows.GetCurrentProcessToken().IsElevated() {
		return fmt.Errorf("桌面 TUN 停止助手需要 Windows 管理员授权")
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil || pid <= 1 {
		return fmt.Errorf("无效的桌面 TUN 内核进程")
	}
	if !isWindowsTunCore(uint32(pid)) {
		return fmt.Errorf("进程 %d 不是已授权的 TUN 内核", pid)
	}
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	if err := windows.TerminateProcess(handle, 0); err != nil {
		return err
	}
	if _, err := windows.WaitForSingleObject(handle, 5000); err != nil {
		return err
	}
	return nil
}

// isWindowsTunCore 要求目标进程位于授权助手创建的 %SystemRoot%\Temp\sbm-tun-* 目录。
func isWindowsTunCore(pid uint32) bool {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	buf := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil {
		return false
	}
	path := strings.ToLower(windows.UTF16ToString(buf[:size]))
	systemDir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return false
	}
	prefix := strings.ToLower(filepath.Join(systemDir, "Temp")) + `\sbm-tun-`
	return strings.HasPrefix(path, prefix) && strings.HasSuffix(path, `\sing-box.exe`)
}

// verifyTunCorePid 核实 PID 仍是授权助手创建的内核；无权限查询时返回 false，
// 由提权助手（UAC）重新校验后处理。
func verifyTunCorePid(pid int) bool {
	if pid <= 1 {
		return false
	}
	return isWindowsTunCore(uint32(pid))
}

// tunDNSRuleNeeded 只适用于 Linux: Windows 没有 polkit, 恒为不需要。
func tunDNSRuleNeeded() bool { return false }
