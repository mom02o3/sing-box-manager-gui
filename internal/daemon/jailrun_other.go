//go:build !linux

package daemon

import "fmt"

// JailRunSource 在非 Linux 平台没有随包分发的 jail-run。
func JailRunSource() string { return "" }

// JailRunTarget 在非 Linux 平台不安装 jail-run。
func JailRunTarget() string { return "" }

func ValidateJailRun() error { return fmt.Errorf("jail-run 仅在 Linux 上可用") }

func InstallJailRun(string) (string, error) { return "", ValidateJailRun() }
