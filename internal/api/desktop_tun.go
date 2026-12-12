package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/builder"
	"github.com/xiaobei/singbox-manager/internal/daemon"
)

func (s *Server) getDesktopTun(c *gin.Context) {
	if !s.operationMu.TryLock() {
		c.JSON(409, gin.H{"error": "正在切换内核配置"})
		return
	}
	defer s.operationMu.Unlock()
	raw, err := os.ReadFile(s.resolvePath(s.store.GetSettings().ConfigPath))
	if err != nil && !os.IsNotExist(err) {
		c.JSON(500, gin.H{"error": "无法读取已应用配置"})
		return
	}
	c.JSON(200, gin.H{"enabled": hasHostTunInbound(raw) && s.processManager.IsRunning()})
}

func (s *Server) setDesktopTun(c *gin.Context) {
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if c.ShouldBindJSON(&request) != nil || request.Enabled == nil {
		c.JSON(400, gin.H{"error": "需要布尔值 enabled"})
		return
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.desktopStopping {
		c.JSON(409, gin.H{"error": "桌面应用正在退出"})
		return
	}
	enabled := *request.Enabled
	capability := s.tunCap()
	if enabled && !capability.Available {
		manager, ok := s.processManager.(*daemon.ProcessManager)
		if !ok || !capability.CanAuthorize {
			c.JSON(400, gin.H{"error": tunUnavailableError(capability).Error()})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
		defer cancel()
		if err := manager.AuthorizeDesktopTun(ctx); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
	}
	if err := s.applyDesktopTunMode(enabled); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, gin.H{"enabled": enabled})
}

func (s *Server) applyDesktopTunMode(enabled bool) error {
	// jail 与宿主 TUN 互斥：切换宿主 TUN 会重写已应用配置里的 tun 入站。
	if s.jailActive() {
		return fmt.Errorf("jail 启用时不能切换宿主 TUN，请先在设置里关闭 jail")
	}
	previous := s.store.GetSettings()
	settings := *previous
	settings.TunEnabled = enabled
	raw, err := os.ReadFile(s.resolvePath(settings.ConfigPath))
	var candidate []byte
	switch {
	case err == nil:
		if hasHostTunInbound(raw) != enabled {
			version, _ := s.processManager.Version()
			candidate, err = toggleAppliedTun(raw, enabled, version)
		}
	case os.IsNotExist(err):
		if s.store.BackupPendingApply() {
			return fmt.Errorf("请先在配置审阅中应用导入的草案")
		}
		if err := ensureDesktopControlSecret(&settings); err != nil {
			return err
		}
		config, buildErr := s.buildSettings(&settings, false)
		candidate, err = []byte(config), buildErr
	}
	if err != nil {
		return err
	}
	settingsChanged := previous.TunEnabled != enabled || previous.ClashAPISecret != settings.ClashAPISecret
	if settingsChanged {
		if err := s.store.UpdateSettings(&settings); err != nil {
			return err
		}
	}
	switch {
	case candidate != nil && enabled:
		manager, ok := s.processManager.(interface{ ApplyConfigAndStart([]byte) error })
		if ok {
			err = manager.ApplyConfigAndStart(candidate)
		} else {
			err = fmt.Errorf("无法启动桌面 TUN 内核")
		}
	case candidate != nil:
		err = s.processManager.ApplyConfig(candidate)
	case enabled && !s.processManager.IsRunning():
		err = s.processManager.Start()
	}
	if err != nil && settingsChanged {
		return errors.Join(err, s.store.UpdateSettings(previous))
	}
	return err
}

// hasHostTunInbound 报告已应用配置里是否存在宿主网络命名空间的 tun 入站；jail-tun 不算。
func hasHostTunInbound(raw []byte) bool {
	var config struct {
		Inbounds []struct {
			Type  string `json:"type"`
			Tag   string `json:"tag"`
			Netns string `json:"netns"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return false
	}
	for _, inbound := range config.Inbounds {
		if inbound.Type != "tun" {
			continue
		}
		if inbound.Netns == builder.JailNetnsTag || inbound.Tag == builder.JailTunTag {
			continue
		}
		return true
	}
	return false
}

// Change the applied inbounds without publishing unrelated settings or policy drafts.
func toggleAppliedTun(raw []byte, enabled bool, version string) ([]byte, error) {
	var config map[string]json.RawMessage
	var inbounds []json.RawMessage
	if err := json.Unmarshal(raw, &config); err != nil || config == nil {
		return nil, fmt.Errorf("已应用配置格式无效")
	}
	if value := config["inbounds"]; value != nil {
		if err := json.Unmarshal(value, &inbounds); err != nil {
			return nil, err
		}
	}
	next := make([]json.RawMessage, 0, len(inbounds)+1)
	for _, value := range inbounds {
		var inbound struct {
			Type  string `json:"type"`
			Tag   string `json:"tag"`
			Netns string `json:"netns"`
		}
		if err := json.Unmarshal(value, &inbound); err != nil {
			return nil, err
		}
		// jail 相关的 tun 入站不属于宿主 TUN 开关，保留不动。
		if inbound.Type != "tun" || inbound.Netns == builder.JailNetnsTag || inbound.Tag == builder.JailTunTag {
			next = append(next, value)
		}
	}
	if enabled {
		tun, err := json.Marshal(builder.DesktopTunInbound(version))
		if err != nil {
			return nil, err
		}
		next = append(next, tun)
	}
	value, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	config["inbounds"] = value
	return json.MarshalIndent(config, "", "  ")
}
