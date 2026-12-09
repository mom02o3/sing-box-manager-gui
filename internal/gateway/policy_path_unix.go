//go:build !windows

package gateway

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func trustedPath(path string, directory bool) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("辅助服务路径必须为绝对路径")
	}
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		st, e := os.Lstat(p)
		if e != nil {
			return e
		}
		if st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("辅助服务路径必须为 root 所有且不可由组/其他用户写入: %s", p)
		}
		s, ok := st.Sys().(*syscall.Stat_t)
		if !ok || s.Uid != 0 {
			return fmt.Errorf("辅助服务路径不是 root 所有: %s", p)
		}
		if p == path && directory && !st.IsDir() {
			return fmt.Errorf("辅助服务状态路径不是目录")
		}
		if p == "/" {
			break
		}
	}
	return nil
}
