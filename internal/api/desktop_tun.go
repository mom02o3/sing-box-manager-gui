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
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

// desktopTunState 是 /api/desktop/tun 的响应。
// 桌面 TUN 是会话内开关：状态不写入设置，每次启动都从关闭开始。
type desktopTunState struct {
	Enabled bool `json:"enabled"`
	// Available 表示现在点开关就能生效（已授权，或当前进程本身有权限）。
	Available    bool `json:"available"`
	CanAuthorize bool `json:"can_authorize,omitempty"`
	// Orphan 表示内核仍在运行，但停止它所需的授权会话已失效。
	Orphan bool   `json:"orphan,omitempty"`
	Reason string `json:"reason,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

func (s *Server) desktopTunState() desktopTunState {
	capability := s.tunCap()
	running, orphan := s.desktopTunRuntime()
	state := desktopTunState{
		Enabled: running, Available: running || capability.Available,
		CanAuthorize: !running && !capability.Available && capability.CanAuthorize,
		Reason:       capability.Reason, Hint: capability.Hint, Orphan: orphan,
	}
	if state.CanAuthorize {
		// 桌面应用可以自行申请授权，平台层“需要 root”的提示对这里没有意义。
		state.Hint = "开启时会请求系统授权"
		if s.desktopTunSetupNeeded() {
			state.Hint = "首次开启会请求系统授权：顺带安装 DNS polkit 规则（只对当前账号生效），之后不再逐项弹窗"
		}
	} else if s.desktopTunSetupNeeded() {
		// 已具备 TUN 能力 (如以 root 运行) 但 DNS 规则还没装: 开启 TUN 时仍需一次授权补装。
		state.Hint = "首次开启会请求系统授权安装 DNS polkit 规则（只对当前账号生效），之后不再逐项弹窗"
	}
	return state
}

// desktopTunSetupNeeded 报告 Linux 桌面是否还需要安装 DNS polkit 规则; 非桌面进程恒 false。
func (s *Server) desktopTunSetupNeeded() bool {
	if manager, ok := s.processManager.(*daemon.ProcessManager); ok {
		return manager.DesktopTunSetupNeeded()
	}
	return false
}

// desktopTunRuntime 报告 TUN 内核是否真的在运行。
// 管理器自身有 TUN 权限时内核是普通子进程，按运行时开关和运行状态判断；
// 否则以授权助手的身份为准，并由 ProcessManager 核实该 PID 仍是助手创建的内核。
func (s *Server) desktopTunRuntime() (running, orphan bool) {
	if manager, ok := s.processManager.(*daemon.ProcessManager); ok {
		if running, orphan := manager.DesktopTunRunning(); running {
			return running, orphan
		}
	}
	return s.desktopTun.Load() && s.processManager.IsRunning(), false
}

func (s *Server) getDesktopTun(c *gin.Context) {
	if !s.operationMu.TryLock() {
		c.JSON(409, gin.H{"error": "正在切换内核配置"})
		return
	}
	defer s.operationMu.Unlock()
	c.JSON(200, s.desktopTunState())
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
	if err := s.applyDesktopTunMode(c.Request.Context(), *request.Enabled); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, s.desktopTunState())
}

// applyDesktopTunMode 切换会话内 TUN；调用方必须持有 operationMu。
func (s *Server) applyDesktopTunMode(ctx context.Context, enabled bool) error {
	// jail 与宿主 TUN 互斥：切换宿主 TUN 会重写已应用配置里的 tun 入站。
	if s.jailActive() {
		return fmt.Errorf("jail 启用时不能切换宿主 TUN，请先在设置里关闭 jail")
	}
	previous := s.desktopTun.Load()
	if enabled {
		if err := s.prepareDesktopTun(ctx); err != nil {
			return err
		}
	}
	wasRunning := s.processManager.IsRunning()
	s.desktopTun.Store(enabled)
	config, err := s.desktopTunConfig()
	if err != nil {
		s.desktopTun.Store(previous)
		return err
	}
	// 先落盘权威配置再动进程：关闭时即使停止失败，磁盘也不会留下 tun，
	// 否则 TUN 会卡在开启状态，且每次启动都想重新接管全局流量。
	if err := s.processManager.StoreConfig([]byte(config)); err != nil {
		s.desktopTun.Store(previous)
		return err
	}
	var applyErr error
	switch {
	case !wasRunning && enabled:
		applyErr = s.processManager.Start()
	case wasRunning:
		applyErr = s.processManager.Restart()
	}
	if applyErr == nil {
		return nil
	}
	if !enabled {
		// 关闭失败不回滚配置：磁盘保持无 tun，用户可重试并看到真实原因。
		return applyErr
	}
	s.desktopTun.Store(previous)
	revert, err := s.desktopTunConfig()
	if err != nil {
		return errors.Join(applyErr, err)
	}
	if err := s.processManager.StoreConfig([]byte(revert)); err != nil {
		return errors.Join(applyErr, fmt.Errorf("恢复不带 TUN 的桌面配置失败: %w", err))
	}
	return applyErr
}

// tunConfigRejected 报告候选配置自带的宿主 tun 与当前状态不符：
// 桌面模式只在运行时开关打开时允许，服务部署只在当前进程有能力时允许。
// 用于拦下补丁/Agent 写入的 tun 入站，避免内核启动卡在 TUNSETIFF。
func (s *Server) tunConfigRejected(settings *storage.Settings, raw []byte) error {
	if !hasHostTunInbound(raw) {
		return nil
	}
	if s.desktop {
		if s.desktopTun.Load() {
			return nil
		}
		return fmt.Errorf("配置包含 TUN 入站，但桌面 TUN 只在会话内开关打开时生效")
	}
	if reason := s.tunDegradedReason(settings); reason != "" {
		return fmt.Errorf("配置包含 TUN 入站，但当前进程无法创建 TUN：%s", reason)
	}
	return nil
}

// desktopTunConfig 按运行时 TUN 状态渲染桌面配置；桌面模式不使用 settings.TunEnabled。
func (s *Server) desktopTunConfig() (string, error) {
	return s.buildSettings(s.store.GetSettings(), false)
}

// prepareDesktopTun 在需要时向系统申请 TUN 授权。已具备 TUN 能力时通常直接放行,
// 但若 polkit DNS 规则还没安装, 仍需一次授权让助手补装规则 (否则 sing-box 调用
// resolvectl 设置 DNS 时会逐项弹窗); 没有这个缺口就不打扰用户。
func (s *Server) prepareDesktopTun(ctx context.Context) error {
	capability := s.tunCap()
	manager, ok := s.processManager.(*daemon.ProcessManager)
	if !ok {
		if capability.Available {
			return nil
		}
		return tunUnavailableError(capability)
	}
	ruleNeeded := manager.DesktopTunSetupNeeded()
	if capability.Available && !ruleNeeded {
		return nil
	}
	if !capability.CanAuthorize && !ruleNeeded {
		return tunUnavailableError(capability)
	}
	authCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return manager.AuthorizeDesktopTun(authCtx)
}

// reconcileDesktopTun 删除上一次会话遗留在已应用配置里的宿主 tun。
// 桌面模式每次启动都从关闭开始：既不自动接管全局流量，也不要求授权。
func (s *Server) reconcileDesktopTun() error {
	if s.desktopTun.Load() {
		// TUN 正在会话内打开：配置由 applyDesktopTunMode 维护，这里不剥离。
		return nil
	}
	settings := s.store.GetSettings()
	raw, err := os.ReadFile(s.resolvePath(settings.ConfigPath))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !hasHostTunInbound(raw) {
		return nil
	}
	if s.kernelManager != nil {
		if _, err := os.Stat(s.kernelManager.GetBinPath()); err != nil {
			// 内核尚未安装：启动流程会先下载，此处无需重建。
			return nil
		}
	}
	config, err := s.desktopTunConfig()
	if err != nil {
		return err
	}
	if err := s.processManager.StoreConfig([]byte(config)); err != nil {
		return err
	}
	logger.Printf("已应用配置包含宿主 TUN 入站；桌面模式启动时不带 TUN，已重建配置")
	return nil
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
