//go:build !windows

package api

import (
	"path/filepath"
	"syscall"
)

func platformUpdateBlock(path string) string {
	dir := filepath.Dir(path)
	if err := syscall.Access(dir, 2); err != nil { // W_OK
		return "当前用户无权写入 " + dir + "，请手动下载替换"
	}
	return ""
}
