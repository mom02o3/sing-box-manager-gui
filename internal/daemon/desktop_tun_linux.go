package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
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
