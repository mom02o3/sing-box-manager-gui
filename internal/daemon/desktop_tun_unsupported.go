//go:build !linux && !darwin && !windows

package daemon

import (
	"context"
	"fmt"
)

func desktopTunAuthorizationAvailable() bool { return false }

func authorizeDesktopTun(context.Context, string, string) (desktopTunSession, error) {
	return nil, fmt.Errorf("当前平台不支持此 TUN 授权方式")
}

func RunDesktopTunHelper([]string) error {
	return fmt.Errorf("当前平台不支持此 TUN 授权方式")
}

func stopDesktopTunElevated(string, int) error {
	return fmt.Errorf("当前平台不支持此 TUN 授权方式")
}

func RunDesktopTunStopHelper([]string) error {
	return fmt.Errorf("当前平台不支持此 TUN 授权方式")
}

func verifyTunCorePid(int) bool { return false }
func tunDNSRuleNeeded() bool    { return false }
