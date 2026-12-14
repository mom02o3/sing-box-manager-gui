package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func tunElevationCommand(executable string, args ...string) *exec.Cmd {
	return exec.Command("/usr/bin/pkexec", append([]string{"--disable-internal-agent", executable}, args...)...)
}

func tunElevationError(err error, detail string) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 126 {
		return fmt.Errorf("已取消系统授权")
	}
	return fmt.Errorf("无法获得 PolicyKit 授权，请确认桌面会话运行了认证代理（%s）", detail)
}

func tunPeerCredentials(fd int) (tunCredentials, error) {
	credentials, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return tunCredentials{}, err
	}
	return tunCredentials{uid: int(credentials.Uid), gid: int(credentials.Gid), pid: int(credentials.Pid)}, nil
}

func (r *tunCoreRunner) command(config string) (*exec.Cmd, error) {
	if err := os.Chmod(r.dir, 0711); err != nil {
		return nil, err
	}
	if err := os.Chown(config, r.uid, r.gid); err != nil {
		return nil, err
	}
	if err := os.Chmod(config, 0400); err != nil {
		return nil, err
	}
	cmd := exec.Command(r.binary, "run", "-c", config)
	cmd.Dir = r.dataDir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + r.dataDir}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential:  &syscall.Credential{Uid: uint32(r.uid), Gid: uint32(r.gid)},
		AmbientCaps: []uintptr{unix.CAP_NET_ADMIN, unix.CAP_NET_RAW},
	}
	return cmd, nil
}

// tunCoreCommandLine 读取目标进程的命令行，供停止助手校验它确实是授权助手的内核。
// 只有提权后的助手会调用它，因此不受权限限制。
func tunCoreCommandLine(pid int) (string, error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return "", fmt.Errorf("无法读取进程 %d 的命令行: %w", pid, err)
	}
	parts := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	return strings.Join(parts, " "), nil
}
