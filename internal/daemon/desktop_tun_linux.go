package daemon

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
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

//go:embed sbm-tun-dns.rules
var tunDNSRuleTemplate []byte

// tunDNSRuleOwnerMarker 是模板里待替换的所有者占位符(带引号, 只匹配代码里的字符串)。
const tunDNSRuleOwnerMarker = `"__SBM_OWNER__"`

// tunDNSRuleContent 渲染随 sbm 二进制分发的 polkit 规则: 安装到 tunDNSRuleInstallPath 后,
// sing-box 以该账号身份调用 resolvectl 设置 tun0 的 DNS 不再逐项弹窗要求管理员密码。
// 规则只放行这一个账号在本地会话里的几项 resolved DNS 动作, 无法确定账号时返回 nil。
func tunDNSRuleContent(owner string) []byte {
	if owner == "" {
		return nil
	}
	quoted, err := json.Marshal(owner)
	if err != nil {
		return nil
	}
	return bytes.Replace(tunDNSRuleTemplate, []byte(tunDNSRuleOwnerMarker), quoted, 1)
}

// tunDNSRuleNeeded 报告是否还需要安装 polkit 规则: 只有本机 resolvectl 存在
// (sing-box 会用它设置 DNS) 且目标规则不存在/为空时才需要。
func tunDNSRuleNeeded() bool {
	return resolvectlAvailable() && !tunDNSRulePresentAt(tunDNSRuleInstallPath)
}

// resolvectlAvailable 报告 sing-box 设置系统 DNS 会用到 resolvectl。GUI 启动器的 PATH
// 未必包含 /usr/bin, 因此 PATH 里查不到时再按 systemd 的固定位置确认。
func resolvectlAvailable() bool {
	if _, err := exec.LookPath("resolvectl"); err == nil {
		return true
	}
	for _, path := range []string{"/usr/bin/resolvectl", "/bin/resolvectl"} {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// tunDNSRulePresentAt 报告目标规则文件是否存在且非空; 已有内容的规则视为管理员管理,
// 助手不会覆盖它, 只在缺失或为空时安装。
func tunDNSRulePresentAt(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// installTunDNSRuleAt 把内置规则原子写入目标路径 (0644); 已存在则跳过。
// polkitd 会读取目录下的每个 .rules 文件, 因此空内容不落盘。
func installTunDNSRuleAt(content []byte, target string) error {
	if len(content) == 0 || tunDNSRulePresentAt(target) {
		return nil
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("创建规则目录 %s 失败：%w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".sbm-tun-dns-*")
	if err != nil {
		return fmt.Errorf("创建临时规则文件失败：%w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return fmt.Errorf("写入临时规则文件失败：%w", err)
	}
	if err := tmp.Chmod(0644); err != nil {
		tmp.Close()
		return fmt.Errorf("设置规则文件权限失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭临时规则文件失败：%w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("安装 polkit 规则 %s 失败：%w", target, err)
	}
	return nil
}

// tunHelperApplySetup 在首次授权的提权助手中顺带安装 polkit DNS 规则:
// 装好后 sing-box 以该账号身份调用 resolvectl 设置 tun0 DNS 不再逐项弹窗。
// 失败只告警不阻断 TUN 启动 —— 当次会话仍走助手路线创建 TUN, 下次请求授权时可再检测重试。
//
// 这里不给内核二进制写文件能力: 文件能力会常驻在用户可写的 <数据目录>/bin 下,
// 并让之后的内核更新需要 root。需要省掉 pkexec 的用户可自行 setcap。
func tunHelperApplySetup(installRule bool, uid int) {
	if !installRule {
		return
	}
	// 规则按账号收窄: 只有拿到确定的账号名才安装, 否则宁可不装。
	owner, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法确认 TUN DNS polkit 规则所属账号:", err)
		return
	}
	if err := installTunDNSRuleAt(tunDNSRuleContent(owner.Username), tunDNSRuleInstallPath); err != nil {
		fmt.Fprintln(os.Stderr, "安装 TUN DNS polkit 规则失败:", err)
	}
}
