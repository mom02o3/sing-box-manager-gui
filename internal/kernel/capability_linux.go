//go:build linux

package kernel

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// fileCapabilityAttr 是文件能力（setcap）保存的扩展属性名。
const fileCapabilityAttr = "security.capability"

// HasFileCapability 报告内核二进制是否带有文件能力（例如 CAP_NET_ADMIN）。
func HasFileCapability(path string) bool {
	buf := make([]byte, 64)
	n, err := unix.Getxattr(path, fileCapabilityAttr, buf)
	return err == nil && n > 0
}

// preserveFileCapability 把旧内核的文件能力复制到新内核。
// 只有具备 CAP_SETFCAP（root 或等价权限）时才能写入；其余情况返回错误，
// 由调用方在替换后核对并提示重新 setcap，避免 TUN 静默失效。
func preserveFileCapability(source, target string) error {
	buf := make([]byte, 64)
	n, err := unix.Getxattr(source, fileCapabilityAttr, buf)
	if errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取内核文件能力失败: %w", err)
	}
	if n == 0 {
		return nil
	}
	if err := unix.Setxattr(target, fileCapabilityAttr, buf[:n], 0); err != nil {
		return fmt.Errorf("写入内核文件能力失败: %w", err)
	}
	return nil
}

// SetcapHint 给出恢复内核 TUN 能力的具体命令，供错误提示直接展示。
func SetcapHint(path string) string {
	if path == "" {
		return "sudo setcap cap_net_admin,cap_net_raw+ep <数据目录>/bin/sing-box"
	}
	return "sudo setcap cap_net_admin,cap_net_raw+ep " + path
}
