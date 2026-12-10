package daemon

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// RunDesktopTunHelper is the sole entry point started through Windows UAC.
func RunDesktopTunHelper(args []string) error {
	if len(args) != 3 || !windows.GetCurrentProcessToken().IsElevated() {
		return fmt.Errorf("桌面 TUN 助手需要 Windows 管理员授权")
	}
	managerPID, err := strconv.ParseUint(args[2], 10, 32)
	if err != nil || managerPID == 0 {
		return fmt.Errorf("无效的桌面 TUN 管理进程")
	}
	conn, err := openTunPipe(args[0], uint32(managerPID), true)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(25 * time.Second))
	runner, err := stageWindowsTunCore(conn, args[1])
	if err != nil {
		_ = writeTunFrame(conn, []byte(err.Error()))
		return err
	}
	defer os.RemoveAll(runner.dir)
	defer runner.stop()
	if err := writeTunFrame(conn, []byte("0")); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Time{})
	_, _, _ = freeConsole.Call()
	return runner.serve(conn, uint32(managerPID))
}

type windowsTunRunner struct {
	dir, binary, systemDir string
	proc                   *os.Process
	done                   chan struct{}
	job                    windows.Handle
}

func stageWindowsTunCore(conn io.Reader, digest string) (*windowsTunRunner, error) {
	if hash, err := hex.DecodeString(digest); err != nil || len(hash) != sha256.Size {
		return nil, fmt.Errorf("无效的已授权内核摘要")
	}
	var size uint32
	if err := binary.Read(conn, binary.BigEndian, &size); err != nil {
		return nil, err
	}
	if size == 0 || size > maxWindowsTunBinary {
		return nil, fmt.Errorf("已授权内核文件大小无效")
	}
	systemDir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(systemDir, "Temp", "sbm-tun-"+rand.Text())
	// Keep the elevated executable and working directory outside the desktop
	// user's profile. Only an enabled Administrators group or SYSTEM can open it.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)S:(ML;OICI;NW;;;HI)")
	if err != nil {
		return nil, err
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreateDirectory(windows.StringToUTF16Ptr(dir), &sa); err != nil {
		return nil, fmt.Errorf("无法创建管理员 TUN 工作目录: %w", err)
	}
	executable := filepath.Join(dir, "sing-box.exe")
	if err := receiveWindowsTunCore(conn, executable, int64(size), digest); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	return &windowsTunRunner{dir: dir, binary: executable, systemDir: systemDir}, nil
}

func receiveWindowsTunCore(src io.Reader, path string, size int64, digest string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.CopyN(io.MultiWriter(file, hash), src, size)
	closeErr := file.Close()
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

func (r *windowsTunRunner) serve(conn *os.File, managerPID uint32) error {
	var command [1]byte
	for {
		if _, err := io.ReadFull(conn, command[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, windows.ERROR_BROKEN_PIPE) {
				return nil
			}
			return err
		}
		var err error
		switch command[0] {
		case tunStart:
			_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			err = r.start(conn, managerPID)
			_ = conn.SetReadDeadline(time.Time{})
		case tunStop:
			r.stop()
		case tunStat:
		default:
			return fmt.Errorf("无效的 TUN 控制命令")
		}
		result := strconv.Itoa(r.pid())
		if err != nil {
			result = err.Error()
		}
		if err := writeTunFrame(conn, []byte(result)); err != nil {
			return err
		}
	}
}

func (r *windowsTunRunner) start(conn *os.File, managerPID uint32) error {
	name, err := readTunFrame(conn, 256)
	if err != nil {
		return err
	}
	logOutput, err := openTunPipe(string(name), managerPID, false)
	if err != nil {
		return err
	}
	defer logOutput.Close()
	config, err := readTunFrame(conn, 64<<20)
	if err != nil {
		return err
	}
	if r.pid() != 0 || !configHasTun(config) {
		return fmt.Errorf("授权助手仅启动一个 TUN 内核")
	}
	config, err = elevatedTunConfig(config)
	if err != nil {
		return err
	}
	r.stop() // Release the job handle of an earlier core that already exited.
	path := filepath.Join(r.dir, "config.json")
	if err := os.WriteFile(path, config, 0600); err != nil {
		return err
	}
	cmd := exec.Command(r.binary, "run", "-c", path)
	cmd.Dir = r.dir
	cmd.Env = []string{
		"SystemRoot=" + r.systemDir,
		"PATH=" + filepath.Join(r.systemDir, "System32"),
		"USERPROFILE=" + r.dir, "LOCALAPPDATA=" + r.dir, "APPDATA=" + r.dir,
		"TEMP=" + r.dir, "TMP=" + r.dir,
	}
	cmd.Stdout, cmd.Stderr = logOutput, logOutput
	prepareWindowsTunProcess(cmd)
	job, err := startWindowsTunJob(cmd)
	if err != nil {
		return fmt.Errorf("启动已授权的 sing-box: %w", err)
	}
	done := make(chan struct{})
	r.proc, r.done, r.job = cmd.Process, done, job
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return nil
}

func startWindowsTunJob(cmd *exec.Cmd) (windows.Handle, error) {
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
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	var assignErr error
	handleErr := cmd.Process.WithHandle(func(handle uintptr) {
		assignErr = windows.AssignProcessToJobObject(job, windows.Handle(handle))
	})
	if handleErr != nil || assignErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		windows.CloseHandle(job)
		if handleErr != nil {
			return 0, handleErr
		}
		return 0, assignErr
	}
	return job, nil
}

func (r *windowsTunRunner) pid() int {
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

func (r *windowsTunRunner) stop() {
	if r.proc == nil {
		return
	}
	if r.pid() != 0 {
		_ = r.proc.WithHandle(func(handle uintptr) {
			interruptCore(windows.Handle(handle), uint32(r.proc.Pid))
		})
	}
	// Closing the job terminates a core that did not exit on Ctrl+C.
	_ = windows.CloseHandle(r.job)
	<-r.done
	r.proc, r.done, r.job = nil, nil, 0
}
