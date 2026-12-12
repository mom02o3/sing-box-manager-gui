package api

import (
	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

// jailAvailable 判定当前进程是否提供 jail 功能：仅 Linux 桌面应用，且系统允许非特权用户命名空间。
func (s *Server) jailAvailable() bool {
	return s.desktop && s.platform == "linux" && daemon.JailSupported() == nil
}

// jailReason 说明不可用的原因；可用时为空。
func (s *Server) jailReason() string {
	if !s.desktop || s.platform != "linux" {
		return "jail 网络命名空间仅在 Linux 桌面应用中可用"
	}
	if err := daemon.JailSupported(); err != nil {
		return err.Error()
	}
	return ""
}

// jailEnabled 返回当前设置里的开关；存储守卫会在不可用模式把它强制为 false。
func (s *Server) jailEnabled() bool {
	return s.store.GetSettings().JailNetns
}

func (s *Server) jailManager() *daemon.ProcessManager {
	manager, _ := s.processManager.(*daemon.ProcessManager)
	return manager
}

// prepareJail 按当前设置对账持有者：开启时安装 jail-run 并创建持有者，
// 关闭时停持有者并清理 pid 文件。调用方随后需要重新渲染配置，
// 让 network_namespaces 的 path 指向新的持有者。
func (s *Server) prepareJail() error {
	manager := s.jailManager()
	if manager == nil {
		return nil
	}
	enabled := s.jailAvailable() && s.jailEnabled()
	manager.SetJailEnabled(enabled)
	if !enabled {
		return manager.EnsureJail()
	}
	if _, err := daemon.InstallJailRun(s.version); err != nil {
		return err
	}
	return manager.EnsureJail()
}

// jailSettingsGuard 在不具备 jail 能力的模式（服务模式、macOS / Windows 桌面）
// 把开关强制为 false：读取时忽略、写入时覆盖，且不报错，避免备份导入或直接改数据文件把它带进来。
func jailSettingsGuard(available bool) func(*storage.Settings) {
	if available {
		return nil
	}
	return func(settings *storage.Settings) {
		if settings != nil {
			settings.JailNetns = false
		}
	}
}

// rollbackJail 在启用 jail 后的渲染或应用失败时回滚到之前的开关状态，并让持有者与设置重新对齐。
func (s *Server) rollbackJail(previous bool) {
	settings := s.store.GetSettings()
	if settings.JailNetns == previous {
		return
	}
	settings.JailNetns = previous
	if err := s.store.UpdateSettings(settings); err != nil {
		logger.Printf("回滚 jail 开关失败: %v", err)
	}
	if err := s.prepareJail(); err != nil {
		logger.Printf("回滚 jail 持有者失败: %v", err)
	}
}

// jailActive 表示 jail 当前生效：功能可用且开关打开。
func (s *Server) jailActive() bool {
	return s.jailAvailable() && s.jailEnabled()
}
