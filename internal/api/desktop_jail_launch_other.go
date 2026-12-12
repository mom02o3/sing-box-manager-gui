//go:build !linux

package api

import "fmt"

// startJailApp 在非 Linux 平台不可用；接口本身已由 jailAppsGuard 拦下。
func startJailApp([]string) error {
	return fmt.Errorf("jail 应用仅在 Linux 桌面应用中可用")
}
