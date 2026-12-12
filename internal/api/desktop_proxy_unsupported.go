//go:build !linux && !darwin && !windows

package api

import "fmt"

func openDesktopProxyBackend(string) (desktopProxyBackend, error) {
	return nil, fmt.Errorf("当前平台不支持设置系统代理")
}
