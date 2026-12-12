package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

// DesktopTunNeedsAuthorization opens the authorization control for an existing TUN setup.
func (s *Server) DesktopTunNeedsAuthorization() bool {
	if !s.desktop {
		return false
	}
	capability := s.tunCap()
	if capability.Available || !capability.CanAuthorize {
		return false
	}
	settings := s.store.GetSettings()
	if settings.TunEnabled {
		return true
	}
	raw, err := os.ReadFile(s.resolvePath(settings.ConfigPath))
	return err == nil && hasTunInbound(raw)
}

func (s *Server) authorizeDesktopTun(c *gin.Context) {
	manager, ok := s.processManager.(*daemon.ProcessManager)
	if !ok {
		c.JSON(400, gin.H{"error": "桌面 TUN 授权不可用"})
		return
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.desktopStopping {
		c.JSON(409, gin.H{"error": "桌面应用正在退出"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	defer cancel()
	if err := manager.AuthorizeDesktopTun(ctx); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	response := gin.H{"message": "TUN 已获得系统授权"}
	settings := s.store.GetSettings()
	raw, err := os.ReadFile(s.resolvePath(settings.ConfigPath))
	if err == nil && hasTunInbound(raw) {
		if err := s.startInstalledDesktopCore(); err != nil {
			response["warning"] = fmt.Sprintf("已获得授权，启动已应用的 TUN 配置失败: %v", err)
		}
	}
	c.JSON(200, response)
}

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
	previousJail := s.jailEnabled()
	// 先按当前设置对账 jail 持有者（开启时创建，关闭时停持有者并清理 pid 文件）。
	if err := s.prepareJail(); err != nil {
		return err
	}
	jailTurnedOn := s.jailActive() && !previousJail
	if err := s.startDesktopCoreAfterJail(); err != nil {
		if jailTurnedOn {
			// 启用 jail 后渲染或启动失败：回滚到关闭状态，避免设置与运行状态不一致。
			s.rollbackJail(previousJail)
		}
		return err
	}
	return nil
}

func (s *Server) startDesktopCoreAfterJail() error {
	settings := s.store.GetSettings()
	previousSecret := settings.ClashAPISecret
	if err := ensureDesktopControlSecret(settings); err != nil {
		return err
	}
	if previousSecret != settings.ClashAPISecret {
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
	} else if s.jailActive() {
		// 持有者是本次启动新建的，pid 与已应用配置里的 path 不同，必须按新 pid 重新渲染。
		if err := s.applyManagedConfig(); err != nil {
			return err
		}
	}
	if err := s.processManager.Start(); err != nil {
		return err
	}
	logger.Printf("已随桌面应用启动 sing-box")
	return nil
}

func ensureDesktopControlSecret(settings *storage.Settings) error {
	if settings.ClashAPIPort > 0 && settings.ClashAPISecret == "" {
		settings.ClashAPISecret = generateRandomSecret(32)
		if settings.ClashAPISecret == "" {
			return fmt.Errorf("无法生成控制接口密钥")
		}
	}
	return nil
}

func (s *Server) StopDesktopCore() error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	s.desktopStopping = true
	ctx, cancel := desktopProxyWriteContext()
	defer cancel()
	return errors.Join(s.desktopProxy.restore(ctx), s.processManager.Stop())
}
