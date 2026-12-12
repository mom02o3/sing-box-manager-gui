//go:build linux

package api

import (
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// startJailApp 启动 jail 应用并让它脱离本服务：独立会话，不继承标准输出
// （桌面模式把它用作启动握手管道），不等待应用结束。
// 只等很短的时间确认 jail-run 没有立刻失败；应用随后退出不算失败。
func startJailApp(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("无法启动 %s：%w", argv[0], err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("启动失败：%w", err)
		}
	case <-time.After(300 * time.Millisecond):
	}
	return nil
}
