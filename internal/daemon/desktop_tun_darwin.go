package daemon

import (
	"fmt"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"
)

func tunElevationCommand(executable string, args ...string) *exec.Cmd {
	const script = `on run argv
	set commandText to "exec"
	repeat with arg in argv
		set commandText to commandText & " " & quoted form of (contents of arg)
	end repeat
	do shell script commandText with administrator privileges
end run`
	return exec.Command("/usr/bin/osascript", append([]string{"-e", script, "--", executable}, args...)...)
}

func tunElevationError(err error, detail string) error {
	if strings.Contains(detail, "(-128)") {
		return fmt.Errorf("已取消系统授权")
	}
	return fmt.Errorf("无法获得 macOS 管理员授权（%s）: %w", detail, err)
}

func tunPeerCredentials(fd int) (tunCredentials, error) {
	credentials, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return tunCredentials{}, err
	}
	pid, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	return tunCredentials{uid: int(credentials.Uid), pid: pid}, err
}

func (r *tunCoreRunner) command(config string) (*exec.Cmd, error) {
	cmd := exec.Command(r.binary, "run", "-c", config)
	cmd.Dir = r.dir
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + r.dir, "TMPDIR=" + r.dir}
	return cmd, nil
}
