//go:build linux

package tuncap

import (
	"encoding/binary"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// capNetAdmin 是创建与配置 TUN 网卡所需的能力位（capability(7) 第 12 位）。
const capNetAdmin = uint64(1) << 12

// 文件能力 xattr 的 vfs_cap_data 布局：magic_etc（含版本）、permitted 低/高 32 位、inheritable 低/高 32 位。
const (
	fileCapRevisionMask = 0xff000000
	fileCapRevision2    = 0x02000000
	fileCapRevision3    = 0x03000000
	fileCapDataMinLen   = 12
)

// sing-box 由管理器以普通用户身份 exec，因此创建 TUN 的两条可行路径是：
// 管理器自身具备 CAP_NET_ADMIN（root 或 systemd AmbientCapabilities），
// 或者内核二进制带文件能力（setcap），后者能让子进程在 exec 后自行获得该能力。
func detect(kernelPath string) Capability {
	if managerCanCreateTUN() || kernelBinaryCanCreateTUN(kernelPath) {
		return Capability{Available: true}
	}
	// 不推荐给内核二进制 setcap：带文件能力的进程不可 dump，管理器（同一用户）读不到
	// 它的 /proc/<pid>/{cwd,exe}，无法核实自己启动的内核，启动会直接失败。
	hint := "以 root 运行管理器，或用系统级单元的 AmbientCapabilities 给它 CAP_NET_ADMIN"
	return Capability{
		Reason: "当前进程与内核二进制都没有创建 TUN 网卡所需的 CAP_NET_ADMIN 权限",
		Hint:   hint,
	}
}

func managerCanCreateTUN() bool {
	caps, ok := effectiveCapabilities()
	if ok {
		return caps&capNetAdmin != 0
	}
	// 读取不到 capability 时退回按 uid 判断，避免误禁用 root 部署。
	return os.Geteuid() == 0
}

// kernelBinaryCanCreateTUN 读取内核二进制 security.capability 中的 permitted 集合。
func kernelBinaryCanCreateTUN(kernelPath string) bool {
	if kernelPath == "" {
		return false
	}
	buf := make([]byte, 64)
	n, err := unix.Getxattr(kernelPath, "security.capability", buf)
	if err != nil || n < fileCapDataMinLen {
		return false
	}
	return parseFileCapabilities(buf[:n])
}

func parseFileCapabilities(raw []byte) bool {
	if len(raw) < fileCapDataMinLen {
		return false
	}
	magic := binary.LittleEndian.Uint32(raw[0:4])
	if revision := magic & fileCapRevisionMask; revision != fileCapRevision2 && revision != fileCapRevision3 {
		return false
	}
	permittedLow := binary.LittleEndian.Uint32(raw[4:8])
	return uint64(permittedLow)&capNetAdmin != 0
}

// effectiveCapabilities 读取 /proc/self/status 中当前进程的有效能力位图。
func effectiveCapabilities() (uint64, bool) {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	return parseCapEff(string(raw))
}

func parseCapEff(status string) (uint64, bool) {
	for _, line := range strings.Split(status, "\n") {
		value, found := strings.CutPrefix(line, "CapEff:")
		if !found {
			continue
		}
		caps, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		if err != nil {
			return 0, false
		}
		return caps, true
	}
	return 0, false
}
