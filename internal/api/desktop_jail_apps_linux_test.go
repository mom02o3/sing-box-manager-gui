//go:build linux

package api

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// 命名管道不是普通文件：读取会一直阻塞，而请求处理期间持有写锁。
func TestReadDesktopFileRejectsFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo.desktop")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Skip("mkfifo 不可用：", err)
	}
	if _, err := readDesktopFile(fifo); err == nil {
		t.Error("FIFO must be rejected instead of blocking the reader")
	}
	if _, err := os.Stat(fifo); err != nil {
		t.Fatal(err)
	}
}
