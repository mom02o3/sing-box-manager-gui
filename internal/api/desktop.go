package api

import (
	"crypto/sha256"
	"fmt"
	"os"

	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

func NewDesktopServer(store *storage.JSONStore, processManager *daemon.ProcessManager, sbmPath string, port int, version, session string) *Server {
	hash := sha256.Sum256([]byte(session))
	return newServer(store, processManager, nil, nil, sbmPath, port, version, &authManager{desktopTokenHash: &hash})
}

func (s *Server) startDesktopCore() error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.desktopStopping || s.processManager.IsRunning() {
		return nil
	}
	if _, err := os.Stat(s.kernelManager.GetBinPath()); os.IsNotExist(err) {
		return s.kernelManager.StartDownload("")
	} else if err != nil {
		return err
	}
	return s.startInstalledDesktopCore()
}

// Called under operationMu, including when the first kernel is installed.
func (s *Server) startInstalledDesktopCore() error {
	if s.desktopStopping {
		return fmt.Errorf("桌面应用正在退出")
	}
	if s.processManager.IsRunning() {
		return nil
	}
	settings := s.store.GetSettings()
	if settings.ClashAPIPort > 0 && settings.ClashAPISecret == "" {
		settings.ClashAPISecret = generateRandomSecret(32)
		if settings.ClashAPISecret == "" {
			return fmt.Errorf("无法生成控制接口密钥")
		}
		if err := s.store.UpdateSettings(settings); err != nil {
			return err
		}
	}
	if _, err := os.Stat(s.resolvePath(settings.ConfigPath)); os.IsNotExist(err) {
		if s.store.BackupPendingApply() {
			return fmt.Errorf("请先在配置审阅中应用导入的草案")
		}
		if err := s.applyManagedConfig(); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := s.processManager.Start(); err != nil {
		return err
	}
	logger.Printf("已随桌面应用启动 sing-box")
	return nil
}

func (s *Server) StopDesktopCore() error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	s.desktopStopping = true
	return s.processManager.Stop()
}
