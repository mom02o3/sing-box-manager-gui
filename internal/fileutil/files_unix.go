//go:build !windows

package fileutil

import "os"

func Rename(from, to string) error { return os.Rename(from, to) }

func SyncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func PrivateDir(path string) error { return os.MkdirAll(path, 0700) }

func CheckPrivateFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return &os.PathError{Op: "检查私有文件", Path: path, Err: os.ErrPermission}
	}
	return nil
}
