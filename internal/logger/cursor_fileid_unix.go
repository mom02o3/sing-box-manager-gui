//go:build !windows

package logger

import (
	"fmt"
	"os"
	"syscall"
)

func openLogFile(path string, appendOnly bool) (*os.File, error) {
	if appendOnly {
		return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	}
	return os.Open(path)
}

func removeLogBackup(path string) error { return os.Remove(path) }

func logFileID(_ *os.File, info os.FileInfo) (string, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("无法取得日志文件身份")
	}
	return fmt.Sprintf("%x-%x", stat.Dev, stat.Ino), nil
}
