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

// tunCoreCommandLine 读取目标进程的命令行，供停止助手校验它确实是授权助手的内核。
// 只有提权后的助手会调用它；/bin/ps 对 root 进程同样可读。
func tunCoreCommandLine(pid int) (string, error) {
	out, err := exec.Command("/bin/ps", "-p", fmt.Sprint(pid), "-o", "command=").Output()
	if err != nil {
		return "", fmt.Errorf("无法读取进程 %d 的命令行: %w", pid, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// tunDNSRuleNeeded 只适用于 Linux: macOS 没有 polkit/resolvectl, 恒为不需要。
func tunDNSRuleNeeded() bool { return false }

// tunHelperApplySetup 在 macOS 上无事可做 (无规则可装)。
func tunHelperApplySetup(bool, int) {}
