//go:build linux || darwin

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func desktopTunAuthorizationAvailable() bool { return true }

type unixTunSession struct {
	mu   sync.Mutex
	conn *net.UnixConn
}

func authorizeDesktopTun(ctx context.Context, kernel, dataDir string) (desktopTunSession, error) {
	input, err := os.Open(kernel)
	if err != nil {
		return nil, fmt.Errorf("请先安装 sing-box 内核: %w", err)
	}
	hash := sha256.New()
	_, err = io.Copy(hash, input)
	input.Close()
	if err != nil {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("/tmp", "sbm-tun-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	addr := &net.UnixAddr{Name: filepath.Join(dir, "control"), Net: "unix"}
	listener, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, err
	}
	defer listener.Close()

	cmd := tunElevationCommand(executable, "--internal-desktop-tun", addr.Name, kernel, dataDir,
		hex.EncodeToString(hash.Sum(nil)), strconv.Itoa(os.Geteuid()), strconv.Itoa(os.Getpid()),
		tunBoolArg(tunDNSRuleNeeded()))
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("无法打开系统授权窗口: %w", err)
	}
	launch := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if err != nil {
			launch <- tunElevationError(err, strings.TrimSpace(diagnostic.String()))
			return
		}
		launch <- fmt.Errorf("系统授权进程提前退出")
	}()
	acceptDone := make(chan struct{})
	defer close(acceptDone)
	accepted := make(chan *net.UnixConn)
	go func() {
		for {
			conn, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			peer, err := tunPeer(conn)
			if err != nil || peer.uid != 0 {
				conn.Close()
				continue
			}
			select {
			case accepted <- conn:
			case <-acceptDone:
				conn.Close()
			}
			return
		}
	}()
	select {
	case conn := <-accepted:
		session := &unixTunSession{conn: conn}
		if _, err := session.request(tunStat, nil, nil); err != nil {
			session.close()
			return nil, fmt.Errorf("无法初始化 TUN 内核授权: %w", err)
		}
		return session, nil
	case err := <-launch:
		return nil, err
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("系统授权请求已结束: %w", ctx.Err())
	}
}

func (s *unixTunSession) request(action byte, config []byte, log *os.File) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return -1, err
	}
	var control []byte
	if log != nil {
		control = unix.UnixRights(int(log.Fd()))
	}
	if _, _, err := s.conn.WriteMsgUnix([]byte{action}, control, nil); err != nil {
		s.close()
		return -1, err
	}
	if config != nil {
		if err := writeTunFrame(s.conn, config); err != nil {
			s.close()
			return -1, err
		}
	}
	result, err := readTunFrame(s.conn, 4096)
	if err != nil {
		s.close()
		return -1, err
	}
	pid, err := strconv.Atoi(string(result))
	if err != nil {
		return -1, fmt.Errorf("%s", result)
	}
	return pid, nil
}

func (s *unixTunSession) start(config []byte, log *os.File) (int, error) {
	return s.request(tunStart, config, log)
}

func (s *unixTunSession) pid() (int, error) {
	return s.request(tunStat, nil, nil)
}

func (s *unixTunSession) stop() error {
	_, err := s.request(tunStop, nil, nil)
	return err
}

func (s *unixTunSession) close() { _ = s.conn.Close() }

type tunCredentials struct {
	uid, gid, pid int
}

func tunPeer(conn *net.UnixConn) (tunCredentials, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return tunCredentials{}, err
	}
	var peer tunCredentials
	var peerErr error
	err = raw.Control(func(fd uintptr) { peer, peerErr = tunPeerCredentials(int(fd)) })
	if err != nil {
		return tunCredentials{}, err
	}
	return peer, peerErr
}

// RunDesktopTunHelper is started by the desktop's OS authorization dialog.
// Its only control channel is the requesting manager's private Unix socket.
func RunDesktopTunHelper(args []string) error {
	if os.Geteuid() != 0 || len(args) != 7 {
		return fmt.Errorf("桌面 TUN 助手需要系统授权")
	}
	if args[6] != "0" && args[6] != "1" {
		return fmt.Errorf("无效的桌面 TUN 授权进程")
	}
	uid, uidErr := strconv.Atoi(args[4])
	pid, pidErr := strconv.Atoi(args[5])
	if uidErr != nil || pidErr != nil || uid <= 0 || pid <= 0 {
		return fmt.Errorf("无效的桌面 TUN 授权进程")
	}
	rawConn, err := net.DialTimeout("unix", args[0], 3*time.Second)
	if err != nil {
		return err
	}
	conn := rawConn.(*net.UnixConn)
	defer conn.Close()
	peer, err := tunPeer(conn)
	if err != nil || peer.uid != uid || peer.pid != pid {
		return fmt.Errorf("无法确认桌面 TUN 控制连接的身份")
	}
	dir, err := os.MkdirTemp("/tmp", "sbm-tun-core-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// Keep an immutable copy of the approved binary for this authorization.
	binaryPath := filepath.Join(dir, "sing-box")
	if err := copyApprovedTunCore(args[1], binaryPath, args[3]); err != nil {
		return err
	}
	// 首次授权顺带安装 polkit DNS 规则 (Linux, 仅对该账号生效), 使 sing-box 之后
	// 调用 resolvectl 设置 TUN DNS 时不再逐项弹窗; macOS 无规则可装。
	tunHelperApplySetup(args[6] == "1", uid)
	runner := &tunCoreRunner{dir: dir, binary: binaryPath, dataDir: args[2], uid: uid, gid: peer.gid}
	defer runner.stop()
	return runner.serve(conn)
}

// tunCoreCommandPattern 匹配授权助手自己创建的私有内核布局：
// /tmp/sbm-tun-core-XXXX/sing-box run -c /tmp/sbm-tun-core-XXXX/config.json
var tunCoreCommandPattern = regexp.MustCompile(`^(?:\S*/)?sbm-tun-core-\S+/sing-box run -c (?:\S*/)?sbm-tun-core-\S+/config\.json$`)

// verifyTunCorePid 核实 PID 仍是授权助手创建的内核，供普通权限的终止路径使用。
// 助手的私有目录布局由 tunCoreCommandPattern 唯一确定，PID 复用后无法通过校验。
func verifyTunCorePid(pid int) bool {
	if pid <= 1 {
		return false
	}
	command, err := tunCoreCommandLine(pid)
	return err == nil && tunCoreCommandPattern.MatchString(command)
}

// stopDesktopTunElevated 在授权会话失效后再次申请系统授权，终止遗留的 TUN 内核。
// 助手的 PID 和身份都来自上一次授权，无法用普通信号处理。
func stopDesktopTunElevated(kernelPath string, pid int) error {
	if pid <= 1 {
		return fmt.Errorf("无效的 TUN 内核进程")
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	// kernelPath 只用于界面提示，助手以进程命令行作为唯一信任依据。
	if kernelPath == "" {
		return fmt.Errorf("缺少内核路径")
	}
	cmd := tunElevationCommand(executable, "--internal-desktop-tun-stop", strconv.Itoa(pid))
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(diagnostic.String())
		if detail == "" {
			detail = err.Error()
		}
		return tunElevationError(err, detail)
	}
	return nil
}

// RunDesktopTunStopHelper is started by the desktop's OS authorization dialog to
// stop a TUN core whose authorization session was lost. It only ever signals a
// process whose command line matches the private layout this helper creates.
func RunDesktopTunStopHelper(args []string) error {
	if os.Geteuid() != 0 || len(args) != 1 {
		return fmt.Errorf("桌面 TUN 停止助手需要系统授权")
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil || pid <= 1 {
		return fmt.Errorf("无效的桌面 TUN 内核进程")
	}
	command, err := tunCoreCommandLine(pid)
	if err != nil {
		return err
	}
	if !tunCoreCommandPattern.MatchString(command) {
		return fmt.Errorf("进程 %d 不是已授权的 TUN 内核", pid)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer proc.Release()
	if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	if waitProcessExit(pid, 5*time.Second) {
		return nil
	}
	if err := proc.Kill(); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	if waitProcessExit(pid, 2*time.Second) {
		return nil
	}
	return fmt.Errorf("TUN 内核 %d 未响应终止信号", pid)
}

func copyApprovedTunCore(source, destination, digest string) error {
	fd, err := unix.Open(source, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	input := os.NewFile(uintptr(fd), source)
	defer input.Close()
	info, err := input.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("TUN 内核须为普通文件")
	}
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(output, hash), input)
	closeErr := output.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return fmt.Errorf("内核在授权期间已变化，请重新授权")
	}
	return nil
}

type tunCoreRunner struct {
	dir, binary, dataDir string
	uid, gid             int
	proc                 *os.Process
	done                 chan struct{}
}

func (r *tunCoreRunner) serve(conn *net.UnixConn) error {
	var command [1]byte
	control := make([]byte, unix.CmsgSpace(4))
	for {
		_, size, _, _, err := conn.ReadMsgUnix(command[:], control)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		logFile, err := desktopTunLogFile(control[:size])
		if err != nil {
			return err
		}
		if (command[0] == tunStart) != (logFile != nil) {
			if logFile != nil {
				logFile.Close()
			}
			return fmt.Errorf("无效的桌面内核日志管道")
		}
		var result string
		switch command[0] {
		case tunStart:
			if err := r.start(conn, logFile); err != nil {
				result = err.Error()
			}
		case tunStop:
			r.stop()
		case tunStat:
		default:
			return fmt.Errorf("无效的 TUN 控制命令")
		}
		if result == "" {
			result = strconv.Itoa(r.pid())
		}
		if err := writeTunFrame(conn, []byte(result)); err != nil {
			return err
		}
	}
}

func desktopTunLogFile(control []byte) (*os.File, error) {
	if len(control) == 0 {
		return nil, nil
	}
	messages, err := unix.ParseSocketControlMessage(control)
	if err != nil || len(messages) != 1 {
		return nil, fmt.Errorf("缺少桌面内核日志管道")
	}
	files, err := unix.ParseUnixRights(&messages[0])
	if err != nil || len(files) != 1 {
		for _, fd := range files {
			_ = unix.Close(fd)
		}
		return nil, fmt.Errorf("无效的桌面内核日志管道")
	}
	unix.CloseOnExec(files[0])
	var stat unix.Stat_t
	if err := unix.Fstat(files[0], &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		_ = unix.Close(files[0])
		return nil, fmt.Errorf("桌面内核日志输出须为管道")
	}
	return os.NewFile(uintptr(files[0]), "sing-box log"), nil
}

func (r *tunCoreRunner) start(conn *net.UnixConn, logFile *os.File) error {
	defer logFile.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	raw, err := readTunFrame(conn, 64<<20)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return err
	}
	if r.pid() != 0 || !configHasTun(raw) {
		return fmt.Errorf("授权助手仅启动一个 TUN 内核")
	}
	if runtime.GOOS == "darwin" {
		raw, err = elevatedTunConfig(raw)
		if err != nil {
			return err
		}
	}
	config := filepath.Join(r.dir, "config.json")
	if err := os.WriteFile(config, raw, 0600); err != nil {
		return err
	}
	cmd, err := r.command(config)
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动已授权的 sing-box: %w", err)
	}
	done := make(chan struct{})
	r.proc, r.done = cmd.Process, done
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return nil
}

func (r *tunCoreRunner) pid() int {
	if r.proc == nil {
		return 0
	}
	select {
	case <-r.done:
		return 0
	default:
		return r.proc.Pid
	}
}

func (r *tunCoreRunner) stop() {
	if r.pid() == 0 {
		return
	}
	_ = r.proc.Signal(syscall.SIGTERM)
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		_ = r.proc.Kill()
		<-r.done
	}
}
