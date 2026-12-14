//go:build windows

package daemon

// CheckDataDirOwner 在 Windows 上由文件 ACL 决定，不额外判断属主。
func CheckDataDirOwner(string) error { return nil }
