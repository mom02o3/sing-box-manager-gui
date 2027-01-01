package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shirou/gopsutil/v3/process"
	"github.com/xiaobei/singbox-manager/internal/builder"
	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/dnsquery"
	"github.com/xiaobei/singbox-manager/internal/domaincheck"
	"github.com/xiaobei/singbox-manager/internal/gateway"
	"github.com/xiaobei/singbox-manager/internal/kernel"
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/parser"
	"github.com/xiaobei/singbox-manager/internal/service"
	"github.com/xiaobei/singbox-manager/internal/storage"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
	"github.com/xiaobei/singbox-manager/web"
)

// generateRandomSecret 生成随机密钥
func generateRandomSecret(length int) string {
	bytes := make([]byte, length)
	if _, err := rand.Read(bytes); err != nil {
		// 如果加密随机数生成失败，返回空字符串
		return ""
	}
	return hex.EncodeToString(bytes)[:length]
}

// Server API 服务器
type Server struct {
	platform        string
	desktop         bool
	desktopStopping bool              // guarded by operationMu
	desktopProxy    desktopProxyState // guarded by operationMu
	// desktopTun 是桌面会话内的 TUN 开关：不落设置，每次启动都从关闭开始。
	// 用原子值是因为配置预览/差异接口会在 operationMu 之外读取它。
	desktopTun        atomic.Bool
	gateway           gatewayController
	writeMu           sync.Mutex
	auth              *authManager
	allowedNetworks   []*net.IPNet
	operationMu       sync.Mutex
	runtimeDelaySlots chan struct{}
	runtimeWriteMu    sync.Mutex
	observedClients   gatewayClientTracker
	domainLog         domainLogTracker
	dnsQueries        *dnsquery.Journal
	dnsDomainCheck    *domaincheck.Checker
	store             *storage.JSONStore
	subService        *service.SubscriptionService
	coreRestart       coreRestartState  // guarded by operationMu
	coreRestartPolicy coreRestartPolicy // 测试可覆盖退避与上限
	processManager    processController
	launchdManager    *daemon.LaunchdManager
	systemdManager    *daemon.SystemdManager
	kernelManager     *kernel.Manager
	// tunCapability 判断当前进程能否创建 TUN；测试可替换，避免依赖运行用户。
	tunCapability     func() tuncap.Capability
	scheduler         *service.Scheduler
	agentTokens       *agentTokenStore
	agent             *agentManager
	auditLog          *auditLog
	fetchSubscription func(*storage.Subscription) error
	probeRuleSet      func(context.Context, string) (int, error) // 测试替换，默认直连请求
	bootID            func() string
	bootWarning       atomic.Pointer[bootStatus]
	router            *gin.Engine
	sbmPath           string // sbm 可执行文件路径
	port              int    // Web 服务端口
	version           string // sbm 版本号

	managementFingerprint string // 实际加载的管理 HTTPS 证书摘要，不读取客户端证书
	managementPubkeyPin   string // 同一证书的公钥摘要，供接入脚本的 curl 固定
	agentClients          *agentClientCache
	updater               *selfUpdater
	execSelf              func(string, []string, []string) error // 测试替换，默认 syscall.Exec
	cpuSamples            cpuSampler
}

// NewServer 创建 API 服务器
func NewServer(store *storage.JSONStore, processManager *daemon.ProcessManager, launchdManager *daemon.LaunchdManager, systemdManager *daemon.SystemdManager, sbmPath string, port int, version string) *Server {
	return newServer(store, processManager, launchdManager, systemdManager, sbmPath, port, version, nil)
}

func newServer(store *storage.JSONStore, processManager *daemon.ProcessManager, launchdManager *daemon.LaunchdManager, systemdManager *daemon.SystemdManager, sbmPath string, port int, version string, desktopAuth *authManager) *Server {
	gin.SetMode(gin.ReleaseMode)

	// 创建内核管理器
	kernelManager := kernel.NewManager(store.GetDataDir(), store.GetSettings)

	s := &Server{
		store:             store,
		platform:          runtime.GOOS,
		desktop:           desktopAuth != nil,
		gateway:           gateway.NewClient(gateway.DefaultSocket),
		processManager:    processManager,
		launchdManager:    launchdManager,
		systemdManager:    systemdManager,
		kernelManager:     kernelManager,
		router:            gin.New(),
		sbmPath:           sbmPath,
		port:              port,
		version:           version,
		runtimeDelaySlots: make(chan struct{}, 4),
		coreRestartPolicy: defaultCoreRestartPolicy(),
		dnsQueries:        dnsquery.New(filepath.Join(store.GetDataDir(), "dns-queries")),
		dnsDomainCheck:    domaincheck.New(filepath.Join(store.GetDataDir(), "domain-lists", "anti-ad.txt")),
	}
	// 真实能力探测按内核路径生成修复提示；测试可以替换该字段。
	s.tunCapability = func() tuncap.Capability { return tuncap.Detect(kernelManager.GetBinPath()) }
	if s.desktop {
		s.tunCapability = processManager.DesktopTunCapability
		s.desktopProxy = newDesktopProxyState(store.GetDataDir())
	}
	// jail 只在 Linux 桌面可用；其他模式由存储守卫把开关强制为 false（读写都覆盖，且不报错）。
	if guard := jailSettingsGuard(s.jailAvailable()); guard != nil {
		store.SetSettingsGuard(guard)
	}
	s.subService = service.NewSubscriptionService(store, s.subscriptionProxyURL)
	s.scheduler = service.NewScheduler(store, s.subService)

	if s.desktop {
		s.auth = desktopAuth
	} else {
		s.auth, _ = newAuth(store.GetDataDir())
		if tokens, err := newAgentTokenStore(store.GetDataDir()); err == nil {
			s.agentTokens = tokens
		} else {
			logger.Printf("Agent 令牌不可用: %v", err)
		}
		s.agent = newAgentManager(store.GetDataDir())
		if s.agent.err != nil {
			logger.Printf("Agent 变更日志不可用，已暂停配置写入: %v", s.agent.err)
		}
		s.auditLog = newAuditLog(filepath.Join(store.GetDataDir(), "agent"))
		s.agentClients = newAgentClientCache(store.GetDataDir(), sbmPath, version, func() string { return store.GetSettings().GithubProxy })
		s.updater = newSelfUpdater(version)
	}
	s.execSelf = syscall.Exec
	// 内核意外退出时由进程管理器回调，按设置自动重启。测试可能不提供真实进程管理器。
	if processManager != nil {
		processManager.SetCoreExitHandler(s.onCoreUnexpectedExit)
	}
	s.fetchSubscription = s.subService.Fetch
	s.bootID = readBootID
	s.probeRuleSet = probeRuleSet
	kernelManager.SetInstallHook(func(candidate string) error {
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		if err := s.recoverConfigPatchPublication(); err != nil {
			return fmt.Errorf("补丁发布尚未恢复: %w", err)
		}
		if s.desktopStopping {
			return fmt.Errorf("桌面应用正在退出")
		}
		_, statErr := os.Stat(kernelManager.GetBinPath())
		if err := processManager.InstallKernel(candidate); err != nil {
			return err
		}
		if s.desktop && os.IsNotExist(statErr) {
			if s.store.BackupPendingApply() {
				return nil
			}
			return s.startInstalledDesktopCore()
		}
		return nil
	})
	// 设置调度器的更新回调
	s.scheduler.SetWriteGuard(&s.writeMu)
	s.scheduler.SetUpdateCallback(s.autoApplyConfig)
	s.scheduler.SetSkip(func() bool { return s.agentWriteBlocked() || s.configPatchPublicationPending() })

	s.setupRoutes()
	return s
}

// StartScheduler 启动定时任务调度器
func (s *Server) StartScheduler() {
	s.scheduler.Start()
	if !s.desktop {
		s.startGatewayClientObservation()
		s.updater.run(func() bool { return !s.store.GetSettings().UpdateCheckDisabled }, func() string { return s.store.GetSettings().GithubProxy })
	}
}

// StopScheduler 停止定时任务调度器
func (s *Server) StopScheduler() {
	if !s.desktop {
		s.updater.shutdown()
		s.stopGatewayClientObservation()
	}
	s.scheduler.Stop()
}

// setupRoutes 设置路由
func (s *Server) setupRoutes() {
	s.router.Use(s.recoverRequest, s.securityBoundary)
	s.router.SetTrustedProxies(nil)
	s.router.GET("/api/auth/status", s.authStatus)
	if !s.desktop {
		s.router.POST("/api/auth/setup", s.login)
		s.router.POST("/api/auth/login", s.login)
		s.router.POST("/api/auth/logout", s.logout)
		s.setupAgentRoutes()
	}

	// API 路由组
	api := s.router.Group("/api", s.requireAuth, func(c *gin.Context) {
		if c.Request.Method != "GET" {
			if !strings.HasPrefix(c.Request.URL.Path, "/api/runtime/") {
				s.writeMu.Lock()
				defer s.writeMu.Unlock()
				if !s.configPatchWriteGate(c) {
					return
				}
			}
			// 取得 writeMu 后再检查，Agent 确认窗口内只放行认证、令牌与确认/恢复操作。
			if !strings.HasPrefix(c.Request.URL.Path, "/api/auth/") && !strings.HasPrefix(c.Request.URL.Path, "/api/agent/") && s.agentGateResponse(c) {
				return
			}
		}
		c.Next()
	})
	{
		if s.desktop {
			api.GET("/desktop/tun", s.getDesktopTun)
			api.PUT("/desktop/tun", s.setDesktopTun)
			api.GET("/desktop/jail", s.getDesktopJail)
			// jail 应用管理：仅 Linux 桌面且系统支持 jail 时可用（handler 内再校验一次）。
			api.GET("/desktop/jail/apps", s.listJailApps)
			api.POST("/desktop/jail/apps", s.createJailApp)
			api.PUT("/desktop/jail/apps/:file/hidden-original", s.setJailAppOriginalHidden)
			api.POST("/desktop/jail/apps/:file/launch", s.launchJailApp)
			api.DELETE("/desktop/jail/apps/:file", s.deleteJailApp)
			api.GET("/desktop/jail/desktop-entries", s.listJailDesktopEntries)
			api.GET("/desktop/system-proxy", s.getDesktopSystemProxy)
			api.PUT("/desktop/system-proxy", s.setDesktopSystemProxy)
		} else {
			api.POST("/auth/password", s.changePassword)
			s.setupAgentAdminRoutes(api)
			s.setupUpdateRoutes(api)
			s.setupDaemonRoutes(api)
			api.PUT("/settings/auto-start", s.updateCoreAutoStart)
		}
		s.setupRuntimeRoutes(api)
		s.setupDeploymentRoutes(api)
		api.GET("/dns/queries", s.getDNSQueries)
		api.GET("/dns/queries/export", s.exportDNSQueries)
		api.PUT("/dns/queries/settings", s.updateDNSQuerySettings)
		api.POST("/dns/queries/domain-list/refresh", s.refreshDNSDomainList)
		// 订阅管理
		api.GET("/subscriptions", s.getSubscriptions)
		api.POST("/subscriptions", s.addSubscription)
		api.PUT("/subscriptions/:id", s.updateSubscription)
		api.DELETE("/subscriptions/:id", s.deleteSubscription)
		api.POST("/subscriptions/:id/refresh", s.refreshSubscription)
		api.POST("/subscriptions/refresh-all", s.refreshAllSubscriptions)

		api.GET("/subscription-exclusions", s.listSubscriptionExclusions)
		api.POST("/subscription-exclusions/preview", s.previewSubscriptionExclusion)
		api.POST("/subscription-exclusions", s.saveSubscriptionExclusion)
		api.PUT("/subscription-exclusions/:id", s.saveSubscriptionExclusion)
		api.DELETE("/subscription-exclusions/:id", s.deleteSubscriptionExclusion)

		// 过滤器管理
		api.GET("/filters", s.getFilters)
		api.POST("/filters", s.addFilter)
		api.PUT("/filters/:id", s.updateFilter)
		api.DELETE("/filters/:id", s.deleteFilter)

		// 规则管理
		api.GET("/rules", s.getRules)
		api.GET("/rules/domain-blocklist", s.getDomainBlocklist)
		api.PUT("/rules/domain-blocklist", s.updateDomainBlocklist)
		api.POST("/rules/domain-blocklist/domains", s.addBlockedDomain)
		api.PUT("/rules/domain-policies/:id", s.editDomainPolicy)
		api.POST("/rules/domain-policies/:id/domains", s.editDomainPolicy)
		api.POST("/rules", s.addRule)
		api.PUT("/rules/:id", s.updateRule)
		api.PUT("/rules/:id/tail-position", s.moveTailRule)
		api.DELETE("/rules/:id", s.deleteRule)
		api.GET("/custom-rule-sets", s.listCustomRuleSets)
		api.GET("/custom-rule-sets/:tag", s.getCustomRuleSet)
		api.POST("/custom-rule-sets", s.saveCustomRuleSet)
		api.PUT("/custom-rule-sets/:tag", s.saveCustomRuleSet)
		api.DELETE("/custom-rule-sets/:tag", s.deleteCustomRuleSet)

		// 规则组管理
		api.GET("/rule-groups", s.getRuleGroups)
		api.PUT("/rule-groups/:id", s.updateRuleGroup)

		// 规则集验证
		api.GET("/ruleset/validate", s.validateRuleSet)

		// 设置
		api.GET("/settings", s.getSettings)
		api.GET("/settings/final-outbound", s.getFinalOutbound)
		api.PUT("/settings", s.updateSettings)
		api.PUT("/settings/auto-restart", s.updateCoreAutoRestart)
		s.setupSettingsBackupRoutes(api)

		// 本机可用的代理地址候选（局域网访问开关开启时供面板选择）
		api.GET("/system/addresses", s.getLocalAddresses)

		// 系统 hosts
		api.GET("/system-hosts", s.getSystemHosts)

		// 配置生成
		api.POST("/config/generate", s.generateConfig)
		api.POST("/config/apply", s.applyConfig)
		api.GET("/config/preview", s.previewConfig)

		// 服务管理
		api.GET("/service/status", s.getServiceStatus)
		api.PUT("/service/boot-recovery", s.updateBootRecovery)
		api.POST("/service/start", s.startService)
		api.POST("/service/stop", s.stopService)
		api.POST("/service/restart", s.restartService)
		api.POST("/service/reload", s.reloadService)

		// 系统监控
		api.GET("/monitor/system", s.getSystemInfo)
		api.GET("/monitor/logs", s.getLogs)
		api.GET("/monitor/logs/sbm", s.getAppLogs)
		api.GET("/monitor/logs/singbox", s.getSingboxLogs)
		api.GET("/monitor/logs/stream", s.streamLogs)
		api.GET("/monitor/logs/export", s.exportLogs)

		// 节点
		api.GET("/nodes", s.getAllNodes)
		api.GET("/nodes/countries", s.getCountryGroups)
		api.GET("/nodes/country/:code", s.getNodesByCountry)
		api.POST("/nodes/parse", s.parseNodeURL)

		// 手动节点
		api.GET("/manual-nodes", s.getManualNodes)
		api.POST("/manual-nodes", s.addManualNode)
		api.PUT("/manual-nodes/:id", s.updateManualNode)
		api.DELETE("/manual-nodes/:id", s.deleteManualNode)

		// 内核管理
		api.GET("/kernel/info", s.getKernelInfo)
		api.GET("/kernel/releases", s.getKernelReleases)
		api.POST("/kernel/download", s.startKernelDownload)
		api.GET("/kernel/progress", s.getKernelProgress)
	}

	// 静态文件服务（前端，使用嵌入的文件系统）
	distFS, err := web.GetDistFS()
	if err != nil {
		logger.Printf("加载前端资源失败: %v", err)
	} else {
		// 获取 assets 子目录
		assetsFS, _ := fs.Sub(distFS, "assets")
		assets := newStaticAssets(assetsFS)
		s.router.GET("/assets/*filepath", assets.serve)
		s.router.HEAD("/assets/*filepath", assets.serve)

		// 处理根路径和所有未匹配的路由（SPA 支持）；入口页不缓存，升级后立即加载新资源。
		indexHTML, _ := fs.ReadFile(distFS, "index.html")
		serveIndex := func(c *gin.Context) {
			if s.desktop && strings.HasPrefix(c.Request.URL.Path, "/api/") {
				c.Status(http.StatusNotFound)
				return
			}
			c.Header("Cache-Control", "no-cache")
			c.Data(http.StatusOK, "text/html; charset=utf-8", indexHTML)
		}
		s.router.GET("/", serveIndex)
		s.router.NoRoute(serveIndex)
	}
}

func (s *Server) setupDaemonRoutes(api *gin.RouterGroup) {
	api.GET("/launchd/status", s.getLaunchdStatus)
	api.POST("/launchd/install", s.installLaunchd)
	api.POST("/launchd/uninstall", s.uninstallLaunchd)
	api.POST("/launchd/restart", s.restartLaunchd)
	api.GET("/systemd/status", s.getSystemdStatus)
	api.POST("/systemd/install", s.installSystemd)
	api.POST("/systemd/uninstall", s.uninstallSystemd)
	api.POST("/systemd/restart", s.restartSystemd)
	api.GET("/daemon/status", s.getDaemonStatus)
	api.POST("/daemon/install", s.installDaemon)
	api.POST("/daemon/uninstall", s.uninstallDaemon)
	api.POST("/daemon/restart", s.restartDaemon)
}

// ==================== 订阅 API ====================

func (s *Server) getSubscriptions(c *gin.Context) {
	subs := s.subService.GetAll()
	c.JSON(http.StatusOK, gin.H{"data": subs})
}

func (s *Server) addSubscription(c *gin.Context) {
	var req struct {
		Name        string `json:"name" binding:"required"`
		URL         string `json:"url" binding:"required"`
		UseProxy    bool   `json:"use_proxy"`
		ExclusionID string `json:"exclusion_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	var before *storage.AppData
	if req.ExclusionID != "" {
		before = s.store.Snapshot()
		if before.SubscriptionExclusion(req.ExclusionID) == nil {
			c.JSON(400, gin.H{"error": "所选排除配置不存在"})
			return
		}
	}
	sub := storage.Subscription{
		ID: uuid.NewString(), Name: req.Name, URL: req.URL, Enabled: true,
		UseProxy: req.UseProxy, ExclusionID: req.ExclusionID,
	}
	if err := s.fetchSubscription(&sub); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if before != nil {
		candidate := *before
		candidate.Subscriptions = append(slices.Clone(before.Subscriptions), sub)
		if err := s.validateSubscriptionExclusionChange(before, &candidate); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		s.persistSubscriptionExclusionChange(c, before, &candidate, sub, true)
		return
	}
	if err := s.store.AddSubscription(sub); err != nil {
		c.JSON(500, gin.H{"error": "保存订阅失败：" + err.Error()})
		return
	}
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"data": sub, "warning": "添加成功，但自动应用配置失败: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": sub})
}

func (s *Server) updateSubscription(c *gin.Context) {
	id := c.Param("id")
	sub := s.subService.Get(id)
	if sub == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "订阅不存在"})
		return
	}
	oldExclusionID := sub.ExclusionID
	if err := c.ShouldBindJSON(sub); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	sub.ID = id
	if oldExclusionID != "" || sub.ExclusionID != "" {
		before := s.store.Snapshot()
		if sub.ExclusionID != "" && before.SubscriptionExclusion(sub.ExclusionID) == nil {
			c.JSON(400, gin.H{"error": "所选排除配置不存在"})
			return
		}
		candidate := *before
		candidate.Subscriptions = slices.Clone(before.Subscriptions)
		index := slices.IndexFunc(candidate.Subscriptions, func(current storage.Subscription) bool { return current.ID == id })
		if index == -1 {
			c.JSON(404, gin.H{"error": "订阅不存在"})
			return
		}
		affectsConfig := candidate.Subscriptions[index].Enabled || sub.Enabled
		candidate.Subscriptions[index] = *sub
		if affectsConfig {
			if err := s.validateSubscriptionExclusionChange(before, &candidate); err != nil {
				c.JSON(400, gin.H{"error": err.Error()})
				return
			}
		}
		s.persistSubscriptionExclusionChange(c, before, &candidate, sub, affectsConfig)
		return
	}
	if err := s.subService.Update(*sub); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"warning": "更新成功，但自动应用配置失败: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "更新成功"})
}

func (s *Server) deleteSubscription(c *gin.Context) {
	s.deleteNodeSource(c, "subscription")
}

func (s *Server) refreshSubscription(c *gin.Context) {
	id := c.Param("id")

	if err := s.subService.Refresh(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"warning": "刷新成功，但自动应用配置失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "刷新成功"})
}

func (s *Server) refreshAllSubscriptions(c *gin.Context) {
	if err := s.subService.RefreshAll(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"warning": "刷新成功，但自动应用配置失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "刷新成功"})
}

func (s *Server) subscriptionProxyURL() (*url.URL, error) {
	if !s.processManager.IsRunning() {
		return nil, fmt.Errorf("请先启动 sing-box，再通过代理拉取订阅")
	}
	inbound, err := s.appliedMixedInbound()
	if errors.Is(err, errNoAppliedMixedConfig) {
		return nil, fmt.Errorf("请先应用 sing-box 配置，再通过代理拉取订阅")
	}
	if err != nil {
		return nil, err
	}
	return inbound.proxyURL(), nil
}

// ==================== 过滤器 API ====================

func (s *Server) getFilters(c *gin.Context) {
	filters := s.store.GetFilters()
	c.JSON(http.StatusOK, gin.H{"data": filters})
}

func (s *Server) addFilter(c *gin.Context) {
	var filter storage.Filter
	if err := c.ShouldBindJSON(&filter); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	filter.ID = uuid.New().String()
	before, candidate := s.store.Snapshot(), s.store.Snapshot()
	candidate.Filters = append(candidate.Filters, filter)
	s.saveFilterChange(c, before, candidate, &filter)
}

func (s *Server) updateFilter(c *gin.Context) {
	var filter storage.Filter
	if err := c.ShouldBindJSON(&filter); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	filter.ID = c.Param("id")
	before, candidate := s.store.Snapshot(), s.store.Snapshot()
	for i := range candidate.Filters {
		if candidate.Filters[i].ID == filter.ID {
			candidate.Filters[i] = filter
			s.saveFilterChange(c, before, candidate, &filter)
			return
		}
	}
	c.JSON(404, gin.H{"error": "过滤器不存在，请刷新"})
}

func (s *Server) deleteFilter(c *gin.Context) {
	before, candidate := s.store.Snapshot(), s.store.Snapshot()
	for i := range candidate.Filters {
		if candidate.Filters[i].ID == c.Param("id") {
			candidate.Filters = append(candidate.Filters[:i], candidate.Filters[i+1:]...)
			s.saveFilterChange(c, before, candidate, nil)
			return
		}
	}
	c.JSON(404, gin.H{"error": "过滤器不存在，请刷新"})
}

// ==================== 规则 API ====================

func (s *Server) getRules(c *gin.Context) {
	rules := withDefaultDomainPolicies(s.store.GetRules())
	c.JSON(http.StatusOK, gin.H{"data": rules})
}

func (s *Server) addRule(c *gin.Context) {
	var rule storage.Rule
	if err := c.ShouldBindJSON(&rule); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// 生成 ID
	rule.ID = uuid.New().String()

	if err := s.validateManagedRule(rule); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if err := s.store.AddRule(rule); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"data": rule, "warning": "添加成功，但自动应用配置失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": rule})
}

func (s *Server) updateRule(c *gin.Context) {
	id := c.Param("id")
	if isDomainPolicy(id) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请通过域名策略编辑域名后缀"})
		return
	}

	var rule storage.Rule
	if err := c.ShouldBindJSON(&rule); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	rule.ID = id
	if err := s.validateManagedRule(rule); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if err := s.store.UpdateRule(rule); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"warning": "更新成功，但自动应用配置失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "更新成功"})
}

func (s *Server) moveTailRule(c *gin.Context) {
	var req struct {
		NeighborID string `json:"neighbor_id" binding:"required"`
		Step       int    `json:"step"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || (req.Step != -1 && req.Step != 1) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择一条相邻的末尾规则并指定移动方向"})
		return
	}
	if err := s.store.MoveTailRule(c.Param("id"), req.NeighborID, req.Step); err != nil {
		status := http.StatusInternalServerError
		if err == storage.ErrTailRuleOrderChanged {
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"warning": "顺序已保存，但自动应用配置失败: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "顺序已保存"})
}

func (s *Server) deleteRule(c *gin.Context) {
	id := c.Param("id")
	if isDomainPolicy(id) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请在域名策略编辑窗口清空域名列表"})
		return
	}

	if err := s.store.DeleteRule(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	application, warning := s.applyRuleDeletion()
	c.JSON(http.StatusOK, gin.H{"message": "删除成功", "application": application, "warning": warning})
}

// ==================== 规则组 API ====================

func (s *Server) getRuleGroups(c *gin.Context) {
	ruleGroups := s.store.GetRuleGroups()
	c.JSON(http.StatusOK, gin.H{"data": ruleGroups})
}

func (s *Server) updateRuleGroup(c *gin.Context) {
	id := c.Param("id")

	var ruleGroup storage.RuleGroup
	if err := c.ShouldBindJSON(&ruleGroup); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ruleGroup.ID = id
	if err := s.store.UpdateRuleGroup(ruleGroup); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"warning": "更新成功，但自动应用配置失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "更新成功"})
}

// ==================== 规则集验证 API ====================

func (s *Server) validateRuleSet(c *gin.Context) {
	ruleType := c.Query("type") // geosite 或 geoip
	name := c.Query("name")     // 规则集名称

	if ruleType == "" || name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "参数 type 和 name 是必需的"})
		return
	}

	if ruleType != "geosite" && ruleType != "geoip" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "type 必须是 geosite 或 geoip"})
		return
	}

	settings := s.store.GetSettings()
	var url string
	var tag string

	if ruleType == "geosite" {
		tag = "geosite-" + name
		url = settings.RuleSetBaseURL + "/geosite-" + name + ".srs"
	} else {
		tag = "geoip-" + name
		// geoip 使用相对路径
		url = settings.RuleSetBaseURL + "/../rule-set-geoip/geoip-" + name + ".srs"
	}

	// 如果配置了 GitHub 代理，添加代理前缀
	if settings.GithubProxy != "" {
		url = settings.GithubProxy + url
	}

	// 发送 HEAD 请求检查文件是否存在
	client := &http.Client{
		Timeout: 10 * time.Second,
	}

	resp, err := client.Head(url)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{
			"valid":   false,
			"url":     url,
			"tag":     tag,
			"message": "无法访问规则集: " + err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		c.JSON(http.StatusOK, gin.H{
			"valid":   true,
			"url":     url,
			"tag":     tag,
			"message": "规则集存在",
		})
	} else {
		c.JSON(http.StatusOK, gin.H{
			"valid":   false,
			"url":     url,
			"tag":     tag,
			"message": "规则集不存在 (HTTP " + strconv.Itoa(resp.StatusCode) + ")",
		})
	}
}

// ==================== 设置 API ====================

func (s *Server) getSettings(c *gin.Context) {
	settings := s.store.GetSettings()
	settings.WebPort = s.port
	c.JSON(http.StatusOK, gin.H{"data": settings, "backup_pending_apply": s.store.BackupPendingApply()})
}

// tunCap 返回当前进程创建 TUN 的能力；未注入时按真实权限检测。
func (s *Server) tunCap() tuncap.Capability {
	if s.tunCapability != nil {
		return s.tunCapability()
	}
	if s.kernelManager == nil {
		return tuncap.Detect("")
	}
	return tuncap.Detect(s.kernelManager.GetBinPath())
}

// tunUnavailableError 把缺少权限的原因与修复建议合成一条可直接展示的错误。
func tunUnavailableError(capability tuncap.Capability) error {
	reason := capability.Reason
	if reason == "" {
		reason = "当前进程无法创建 TUN 虚拟网卡"
	}
	if capability.Hint == "" {
		return fmt.Errorf("无法启用 TUN：%s", reason)
	}
	return fmt.Errorf("无法启用 TUN：%s；%s", reason, capability.Hint)
}

// tunDegradedReason 报告「有 TUN 意图但当前进程无权限」的原因。
// 服务部署保留意图、按 mixed 降级运行，因此这里只用于提示，不阻止保存。
// 网关角色的 TUN 由辅助服务按自己的能力创建，不受管理器进程权限影响。
func (s *Server) tunDegradedReason(settings *storage.Settings) string {
	if s.desktop || settings == nil || !settings.TunEnabled || settings.DeploymentRole == "gateway" {
		return ""
	}
	capability := s.tunCap()
	if capability.Available {
		return ""
	}
	if capability.Reason == "" {
		return "当前进程无法创建 TUN 虚拟网卡"
	}
	return capability.Reason
}

// tunCapabilityWarning 把降级原因整理成可直接展示的提示；空字符串表示配置可生效。
func (s *Server) tunCapabilityWarning(settings *storage.Settings) string {
	reason := s.tunDegradedReason(settings)
	if reason == "" {
		return ""
	}
	return fmt.Sprintf("已保存 TUN 设置，但当前进程无法创建 TUN（%s）；内核按 mixed 代理运行，具备权限后自动生效", reason)
}

// keepTunIntent 在服务部署下保存 TUN 意图时同时开启内核自动启动，
// 否则重启后不会有进程按该意图拉起内核。
func keepTunIntent(previous, next *storage.Settings) {
	if next == nil || previous == nil || next.DeploymentRole == "gateway" {
		return
	}
	if next.TunEnabled && !previous.TunEnabled {
		next.AutoStartSingBox = true
	}
}

func (s *Server) updateSettings(c *gin.Context) {
	var settings storage.Settings
	if err := c.ShouldBindJSON(&settings); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	storage.NormalizeSettings(&settings)
	previous := s.store.GetSettings()
	settings.ImportedPolicy = previous.ImportedPolicy
	settings.ProxyPlan = previous.ProxyPlan
	// 独立保存的开关不受常规设置表单覆盖。
	settings.UpdateCheckDisabled = previous.UpdateCheckDisabled
	settings.AutoStartSingBox = previous.AutoStartSingBox
	settings.AutoRestartSingBox = previous.AutoRestartSingBox
	if s.desktop {
		settings.WebPort = previous.WebPort
		// 桌面 TUN 是会话内开关：设置表单不读也不写它，避免清掉服务部署保存的意图。
		settings.TunEnabled = previous.TunEnabled
	} else {
		// 保存 TUN 意图时同时开启内核自动启动，重启后才会按意图拉起。
		keepTunIntent(previous, &settings)
	}
	// jail 只在 Linux 桌面可用；其他模式不报错，直接按关闭处理（存储守卫同样会强制为 false）。
	if !s.jailAvailable() {
		settings.JailNetns = false
	}
	if settings.DeploymentRole != previous.DeploymentRole || !reflect.DeepEqual(settings.Gateway, previous.Gateway) {
		c.JSON(400, gin.H{"error": "请从部署与网关页面保存角色并显式应用"})
		return
	}
	if err := storage.ValidateSettings(&settings); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if err := s.validateFinalOutboundChange(previous, &settings); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// 无权限时保留意图并按 mixed 降级运行，只在响应里说明原因。
	tunWarning := s.tunCapabilityWarning(&settings)
	// 控制密钥与 mixed 的 LAN 开关独立，避免切换访问范围时覆盖凭据。
	if settings.ClashAPIPort > 0 && settings.ClashAPISecret == "" {
		settings.ClashAPISecret = generateRandomSecret(32)
		if settings.ClashAPISecret == "" {
			c.JSON(500, gin.H{"error": "无法生成控制接口密钥"})
			return
		}
	}

	if err := s.store.UpdateSettings(&settings); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// jail 开关变化时先对账持有者；失败就回滚开关，避免设置与运行状态不一致。
	jailTurnedOn := settings.JailNetns && !previous.JailNetns
	if settings.JailNetns != previous.JailNetns {
		if err := s.prepareJail(); err != nil {
			s.rollbackJail(previous.JailNetns)
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	// 更新进程管理器的配置路径（sing-box 路径是固定的，无需更新）
	s.processManager.SetConfigPath(s.resolvePath(settings.ConfigPath))

	// 重启调度器（可能更新了定时间隔）
	s.scheduler.Restart()

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		if jailTurnedOn {
			// 启用 jail 后应用失败：回滚到关闭状态，避免设置与运行状态不一致。
			s.rollbackJail(previous.JailNetns)
			c.JSON(http.StatusBadRequest, gin.H{"error": "启用 jail 后应用配置失败，已回滚：" + err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": settings, "warning": "更新成功，但自动应用配置失败: " + err.Error()})
		return
	}

	response := gin.H{"data": settings, "message": "更新成功"}
	if tunWarning != "" {
		response["message"] = "TUN 设置已保存，但当前未生效"
		response["warning"] = tunWarning
	}
	c.JSON(http.StatusOK, response)
}

func (s *Server) updateCoreAutoStart(c *gin.Context) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if c.ShouldBindJSON(&req) != nil || req.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "需要布尔值 enabled"})
		return
	}
	settings := s.store.GetSettings()
	if settings.AutoStartSingBox != *req.Enabled {
		settings.AutoStartSingBox = *req.Enabled
		if err := s.store.UpdateSettings(settings); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"enabled": settings.AutoStartSingBox}})
}

func (s *Server) updateCoreAutoRestart(c *gin.Context) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if c.ShouldBindJSON(&req) != nil || req.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "需要布尔值 enabled"})
		return
	}
	settings := s.store.GetSettings()
	if settings.AutoRestartSingBox != *req.Enabled {
		settings.AutoRestartSingBox = *req.Enabled
		if err := s.store.UpdateSettings(settings); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"data": gin.H{"enabled": settings.AutoRestartSingBox}})
}

// ==================== 系统 hosts API ====================

func (s *Server) getSystemHosts(c *gin.Context) {
	hosts := builder.ParseSystemHosts()

	var entries []storage.HostEntry
	for domain, ips := range hosts {
		entries = append(entries, storage.HostEntry{
			ID:      "system-" + domain,
			Domain:  domain,
			IPs:     ips,
			Enabled: true,
		})
	}

	c.JSON(http.StatusOK, gin.H{"data": entries})
}

// ==================== 配置 API ====================

func (s *Server) generateConfig(c *gin.Context) {
	configJSON, err := s.buildConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": configJSON})
}

func (s *Server) previewConfig(c *gin.Context) {
	configJSON, err := s.buildConfig()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.String(http.StatusOK, configJSON)
}

func (s *Server) applyConfig(c *gin.Context) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if c.Query("patch") == "draft" {
		s.publishConfigPatch(c)
		return
	}
	if err := s.applyManagedConfig(); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	s.explicitApplyResponse(c, "配置已校验并原子应用")
}

func (s *Server) buildConfig() (string, error) { return s.buildData(s.store.Snapshot(), false) }

// resolvePath 将相对路径解析为基于数据目录的绝对路径
func (s *Server) resolvePath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(s.store.GetDataDir(), path)
}

// autoApplyConfig 自动应用配置（如果 sing-box 正在运行）
func (s *Server) autoApplyConfig() error {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	settings := s.store.GetSettings()
	if !s.autoApplyAllowed(settings) {
		return nil
	}
	return s.applyManagedConfig()
}

func (s *Server) autoApplyAllowed(settings *storage.Settings) bool {
	return settings.AutoApply && !s.store.BackupPendingApply() &&
		(settings.DeploymentRole != "gateway" || settings.Gateway.Enabled)
}

func (s *Server) autoApplyChange() (string, error) {
	settings := s.store.GetSettings()
	if !s.autoApplyAllowed(settings) {
		return "saved", nil
	}
	if err := s.autoApplyConfig(); err != nil {
		return "failed", err
	}
	if s.processManager.IsRunning() {
		return "applied", nil
	}
	return "saved", nil
}

// ==================== 服务 API ====================

// StartConfiguredCore 在启动恢复完成后按设置启动已应用的配置。
func (s *Server) StartConfiguredCore() error {
	if s.desktop {
		return s.startDesktopCore()
	}
	settings := s.store.GetSettings()
	if !settings.AutoStartSingBox || s.processManager.IsRunning() {
		return nil
	}
	if err := s.startCoreLocked(); err != nil {
		return err
	}
	logger.Printf("已自动启动 sing-box")
	return nil
}

func (s *Server) getServiceStatus(c *gin.Context) {
	running := s.processManager.IsRunning()
	pid := s.processManager.GetPID()

	version := ""
	if v, err := s.processManager.Version(); err == nil {
		version = v
	}

	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"running":       running,
			"pid":           pid,
			"version":       version,
			"sbm_version":   s.version,
			"boot_recovery": s.bootStatus(s.store.GetSettings()),
		},
	})
}

func (s *Server) startService(c *gin.Context) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.desktop {
		if err := s.startInstalledDesktopCore(); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "服务已启动"})
		return
	}
	if s.store.GetSettings().DeploymentRole == "gateway" {
		s.applyAndStartGateway(c)
		return
	}
	if err := s.processManager.Start(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已启动"})
}

func (s *Server) stopService(c *gin.Context) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	// 用户显式停止：取消可能还在排队的内核自动重启。
	s.cancelCoreRestartLocked()
	if s.desktop {
		ctx, cancel := desktopProxyWriteContext()
		defer cancel()
		if err := s.desktopProxy.restore(ctx); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("恢复系统代理失败: %v", err)})
			return
		}
	}
	settings := s.store.GetSettings()
	if settings.DeploymentRole == "gateway" && gateway.Normalize(settings.Gateway).AccessMode == "dns" && settings.Gateway.Enabled {
		s.stopDNSBypass(c)
		return
	}
	pauseErr := error(nil)
	if settings.DeploymentRole == "gateway" {
		// 先持久化暂停，避免停止后立即断电导致下次意外自启。
		pauseErr = s.setBootPaused(true)
	}
	if err := s.processManager.Stop(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if pauseErr != nil {
		c.JSON(http.StatusOK, gin.H{"message": "服务已停止", "warning": "服务已停止，但无法暂停开机恢复，请检查数据目录权限和空间"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已停止"})
}

func (s *Server) restartService(c *gin.Context) {
	if s.store.GetSettings().DeploymentRole == "gateway" {
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
		s.applyAndStartGateway(c)
		return
	}
	if s.desktop {
		s.operationMu.Lock()
		defer s.operationMu.Unlock()
	}
	if err := s.processManager.Restart(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已重启"})
}

func (s *Server) reloadService(c *gin.Context) {
	s.applyConfig(c)
	/*
		if err := s.processManager.Reload(); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "配置已重载"}) */
}

// ==================== launchd API ====================

func (s *Server) getLaunchdStatus(c *gin.Context) {
	if s.launchdManager == nil {
		c.JSON(http.StatusOK, gin.H{
			"data": gin.H{
				"installed": false,
				"running":   false,
				"plistPath": "",
				"supported": false,
			},
		})
		return
	}

	installed := s.launchdManager.IsInstalled()
	running := s.launchdManager.IsRunning()

	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"installed": installed,
			"running":   running,
			"plistPath": s.launchdManager.GetPlistPath(),
			"supported": true,
		},
	})
}

func (s *Server) installLaunchd(c *gin.Context) {
	if s.launchdManager == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持 launchd 服务"})
		return
	}

	// 获取用户主目录（支持多种方式）
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		// 备用方案：使用 os/user 包
		if u, err := user.Current(); err == nil && u.HomeDir != "" {
			homeDir = u.HomeDir
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "获取用户目录失败"})
			return
		}
	}

	// 确保日志目录存在
	logsDir := s.store.GetDataDir() + "/logs"

	config := daemon.LaunchdConfig{
		SbmPath:    s.sbmPath,
		DataDir:    s.store.GetDataDir(),
		Port:       strconv.Itoa(s.port),
		LogPath:    logsDir,
		WorkingDir: s.store.GetDataDir(),
		HomeDir:    homeDir,
		RunAtLoad:  true,
		KeepAlive:  true,
	}

	if err := s.launchdManager.Install(config); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 安装成功后启动服务
	if err := s.launchdManager.Start(); err != nil {
		c.JSON(http.StatusOK, gin.H{
			"message": "服务已安装，但启动失败: " + err.Error() + "。请重启电脑或手动执行 launchctl load 命令",
			"action":  "manual",
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "服务已安装并启动，您可以关闭此终端窗口。sbm 将在后台运行并开机自启。",
		"action":  "exit",
	})
}

func (s *Server) uninstallLaunchd(c *gin.Context) {
	if s.launchdManager == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持 launchd 服务"})
		return
	}

	if err := s.launchdManager.Uninstall(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已卸载"})
}

func (s *Server) restartLaunchd(c *gin.Context) {
	if s.launchdManager == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持 launchd 服务"})
		return
	}

	if err := s.launchdManager.Restart(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已重启"})
}

// ==================== systemd API ====================

func (s *Server) getSystemdStatus(c *gin.Context) {
	if s.systemdManager == nil {
		c.JSON(http.StatusOK, gin.H{
			"data": gin.H{
				"installed":   false,
				"running":     false,
				"servicePath": "",
				"supported":   false,
			},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"installed":   s.systemdManager.IsInstalled(),
			"running":     s.systemdManager.IsRunning(),
			"servicePath": s.systemdManager.GetServicePath(),
			"supported":   true,
		},
	})
}

func (s *Server) installSystemd(c *gin.Context) {
	if s.store.GetSettings().DeploymentRole == "gateway" {
		c.JSON(400, gin.H{"error": "系统级网关服务由初始化安装器管理；日常网关操作请使用网关检查、应用和恢复"})
		return
	}
	if s.systemdManager == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持 systemd 服务"})
		return
	}

	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		if u, err := user.Current(); err == nil && u.HomeDir != "" {
			homeDir = u.HomeDir
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "获取用户目录失败"})
			return
		}
	}

	logsDir := s.store.GetDataDir() + "/logs"

	config := daemon.SystemdConfig{
		SbmPath:    s.sbmPath,
		DataDir:    s.store.GetDataDir(),
		Port:       strconv.Itoa(s.port),
		LogPath:    logsDir,
		WorkingDir: s.store.GetDataDir(),
		HomeDir:    homeDir,
		RunAtLoad:  true,
		KeepAlive:  true,
	}

	if err := s.systemdManager.Install(config); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	if err := s.systemdManager.Start(); err != nil {
		c.JSON(http.StatusOK, gin.H{
			"message": "服务已安装，但启动失败: " + err.Error() + "。请执行 systemctl --user start singbox-manager",
			"action":  "manual",
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "服务已安装并启动，您可以关闭此终端窗口。sbm 将在后台运行并开机自启。",
		"action":  "exit",
	})
}

func (s *Server) uninstallSystemd(c *gin.Context) {
	if s.store.GetSettings().DeploymentRole == "gateway" {
		c.JSON(400, gin.H{"error": "系统级网关服务由初始化安装器管理；日常网关操作请使用网关检查、应用和恢复"})
		return
	}
	if s.systemdManager == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持 systemd 服务"})
		return
	}

	if err := s.systemdManager.Uninstall(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已卸载"})
}

func (s *Server) restartSystemd(c *gin.Context) {
	if s.store.GetSettings().DeploymentRole == "gateway" {
		c.JSON(400, gin.H{"error": "系统级网关服务由初始化安装器管理；日常网关操作请使用网关检查、应用和恢复"})
		return
	}
	if s.systemdManager == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持 systemd 服务"})
		return
	}

	if err := s.systemdManager.Restart(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已重启"})
}

// ==================== 统一守护进程 API ====================

func (s *Server) getDaemonStatus(c *gin.Context) {
	platform := runtime.GOOS
	var installed, running, supported bool
	var configPath string

	switch platform {
	case "darwin":
		if s.launchdManager != nil {
			supported = true
			installed = s.launchdManager.IsInstalled()
			running = s.launchdManager.IsRunning()
			configPath = s.launchdManager.GetPlistPath()
		}
	case "linux":
		if s.systemdManager != nil {
			supported = true
			installed = s.systemdManager.IsInstalled()
			running = s.systemdManager.IsRunning()
			configPath = s.systemdManager.GetServicePath()
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"data": gin.H{
			"installed":  installed,
			"running":    running,
			"configPath": configPath,
			"supported":  supported,
			"platform":   platform,
		},
	})
}

func (s *Server) installDaemon(c *gin.Context) {
	if s.store.GetSettings().DeploymentRole == "gateway" {
		c.JSON(400, gin.H{"error": "系统级网关服务由初始化安装器管理；日常网关操作请使用网关检查、应用和恢复"})
		return
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || homeDir == "" {
		if u, err := user.Current(); err == nil && u.HomeDir != "" {
			homeDir = u.HomeDir
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "获取用户目录失败"})
			return
		}
	}

	logsDir := s.store.GetDataDir() + "/logs"

	switch runtime.GOOS {
	case "darwin":
		if s.launchdManager == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
			return
		}
		config := daemon.LaunchdConfig{
			SbmPath:    s.sbmPath,
			DataDir:    s.store.GetDataDir(),
			Port:       strconv.Itoa(s.port),
			LogPath:    logsDir,
			WorkingDir: s.store.GetDataDir(),
			HomeDir:    homeDir,
			RunAtLoad:  true,
			KeepAlive:  true,
		}
		if err := s.launchdManager.Install(config); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := s.launchdManager.Start(); err != nil {
			c.JSON(http.StatusOK, gin.H{"message": "服务已安装，但启动失败: " + err.Error(), "action": "manual"})
			return
		}
	case "linux":
		if s.systemdManager == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
			return
		}
		config := daemon.SystemdConfig{
			SbmPath:    s.sbmPath,
			DataDir:    s.store.GetDataDir(),
			Port:       strconv.Itoa(s.port),
			LogPath:    logsDir,
			WorkingDir: s.store.GetDataDir(),
			HomeDir:    homeDir,
			RunAtLoad:  true,
			KeepAlive:  true,
		}
		if err := s.systemdManager.Install(config); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := s.systemdManager.Start(); err != nil {
			c.JSON(http.StatusOK, gin.H{"message": "服务已安装，但启动失败: " + err.Error(), "action": "manual"})
			return
		}
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "服务已安装并启动", "action": "exit"})
}

func (s *Server) uninstallDaemon(c *gin.Context) {
	if s.store.GetSettings().DeploymentRole == "gateway" {
		c.JSON(400, gin.H{"error": "系统级网关服务由初始化安装器管理；日常网关操作请使用网关检查、应用和恢复"})
		return
	}
	var err error
	switch runtime.GOOS {
	case "darwin":
		if s.launchdManager == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
			return
		}
		err = s.launchdManager.Uninstall()
	case "linux":
		if s.systemdManager == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
			return
		}
		err = s.systemdManager.Uninstall()
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
		return
	}

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已卸载"})
}

func (s *Server) restartDaemon(c *gin.Context) {
	if s.store.GetSettings().DeploymentRole == "gateway" {
		c.JSON(400, gin.H{"error": "系统级网关服务由初始化安装器管理；日常网关操作请使用网关检查、应用和恢复"})
		return
	}
	var err error
	switch runtime.GOOS {
	case "darwin":
		if s.launchdManager == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
			return
		}
		err = s.launchdManager.Restart()
	case "linux":
		if s.systemdManager == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
			return
		}
		err = s.systemdManager.Restart()
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前系统不支持守护进程服务"})
		return
	}

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "服务已重启"})
}

// ==================== 监控 API ====================

// ProcessStats 进程资源统计
type ProcessStats struct {
	PID        int     `json:"pid"`
	CPUPercent float64 `json:"cpu_percent"`
	MemoryMB   float64 `json:"memory_mb"`
}

// cpuSampler 记录上次采样的累计 CPU 时间；gopsutil 的 CPUPercent 是进程生命周期平均值，
// 长时间运行后几乎不变化，无法反映当前负载。
type cpuSampler struct {
	mu   sync.Mutex
	last map[int32]cpuSample
}

type cpuSample struct {
	created int64
	total   float64
	at      time.Time
}

func (c *cpuSampler) percent(proc *process.Process) float64 {
	times, err := proc.Times()
	if err != nil {
		return 0
	}
	created, _ := proc.CreateTime()
	now := time.Now()
	total := times.User + times.System
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = make(map[int32]cpuSample)
	}
	prev, ok := c.last[proc.Pid]
	// 只跟踪 sbm 与 sing-box；重启累积的旧 PID 超过上限时整体清理。
	if len(c.last) >= 8 {
		c.last = make(map[int32]cpuSample)
	}
	c.last[proc.Pid] = cpuSample{created: created, total: total, at: now}
	elapsed := now.Sub(prev.at).Seconds()
	if !ok || prev.created != created || elapsed < 0.2 || total < prev.total {
		value, _ := proc.CPUPercent()
		return value
	}
	return (total - prev.total) / elapsed * 100
}

func processStats(pid int32, cpu *cpuSampler) (ProcessStats, bool) {
	proc, err := process.NewProcess(pid)
	if err != nil {
		return ProcessStats{}, false
	}
	var memoryMB float64
	if memInfo, err := proc.MemoryInfo(); err == nil && memInfo != nil {
		memoryMB = float64(memInfo.RSS) / 1024 / 1024
	}
	return ProcessStats{PID: int(pid), CPUPercent: cpu.percent(proc), MemoryMB: memoryMB}, true
}

func (s *Server) getSystemInfo(c *gin.Context) {
	result := gin.H{}

	// 获取 sbm 进程信息
	if stats, ok := processStats(int32(os.Getpid()), &s.cpuSamples); ok {
		result["sbm"] = stats
	}

	// 获取 sing-box 进程信息
	if pid := s.processManager.GetPID(); pid > 0 {
		if stats, ok := processStats(int32(pid), &s.cpuSamples); ok {
			result["singbox"] = stats
		}
	}

	c.JSON(http.StatusOK, gin.H{"data": result})
}

func (s *Server) getLogs(c *gin.Context) {
	lines := 200 // 默认返回 200 行
	if linesParam := c.Query("lines"); linesParam != "" {
		if n, err := strconv.Atoi(linesParam); err == nil && n > 0 {
			lines = n
		}
	}

	// 返回程序日志，不混合 sing-box 输出
	logs, err := logger.ReadAppLogs(lines)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": logs})
}

// getAppLogs 获取应用日志
func (s *Server) getAppLogs(c *gin.Context) {
	lines := 200 // 默认返回 200 行
	if linesParam := c.Query("lines"); linesParam != "" {
		if n, err := strconv.Atoi(linesParam); err == nil && n > 0 {
			lines = n
		}
	}

	logs, err := logger.ReadAppLogs(lines)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": logs})
}

// getSingboxLogs 获取 sing-box 日志
func (s *Server) getSingboxLogs(c *gin.Context) {
	lines := 200 // 默认返回 200 行
	if linesParam := c.Query("lines"); linesParam != "" {
		if n, err := strconv.Atoi(linesParam); err == nil && n > 0 {
			lines = n
		}
	}

	logs, err := logger.ReadSingboxLogs(lines)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": logs})
}

// ==================== 节点 API ====================

func (s *Server) getAllNodes(c *gin.Context) {
	nodes := s.store.GetAllNodes()
	c.JSON(http.StatusOK, gin.H{"data": nodes})
}

func (s *Server) getCountryGroups(c *gin.Context) {
	groups := s.store.GetCountryGroups()
	c.JSON(http.StatusOK, gin.H{"data": groups})
}

func (s *Server) getNodesByCountry(c *gin.Context) {
	code := c.Param("code")
	nodes := s.store.GetNodesByCountry(code)
	c.JSON(http.StatusOK, gin.H{"data": nodes})
}

func (s *Server) parseNodeURL(c *gin.Context) {
	var req struct {
		URL string `json:"url" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	node, err := parser.ParseURL(req.URL)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "解析失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": node})
}

// ==================== 手动节点 API ====================

func (s *Server) getManualNodes(c *gin.Context) {
	nodes := s.store.GetManualNodes()
	c.JSON(http.StatusOK, gin.H{"data": nodes})
}

func (s *Server) addManualNode(c *gin.Context) {
	var node storage.ManualNode
	if err := c.ShouldBindJSON(&node); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// 生成 ID
	node.ID = uuid.New().String()

	if err := s.store.AddManualNode(node); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"data": node, "warning": "添加成功，但自动应用配置失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": node})
}

func (s *Server) updateManualNode(c *gin.Context) {
	id := c.Param("id")

	var node storage.ManualNode
	if err := c.ShouldBindJSON(&node); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	node.ID = id
	if err := s.store.UpdateManualNode(node); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 自动应用配置
	if err := s.autoApplyConfig(); err != nil {
		c.JSON(http.StatusOK, gin.H{"warning": "更新成功，但自动应用配置失败: " + err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "更新成功"})
}

func (s *Server) deleteManualNode(c *gin.Context) {
	s.deleteNodeSource(c, "manual_node")
}

// ==================== 内核管理 API ====================

// getKernelInfo 同时返回内核信息与当前进程的 TUN 能力，供设置页判定按钮可用性。
// tun_degraded 说明服务部署下 TUN 意图为何没有生效，界面据此显示告警。
func (s *Server) getKernelInfo(c *gin.Context) {
	info := s.kernelManager.GetInfo(s.processManager.Version)
	data := struct {
		*kernel.KernelInfo
		Tun         tuncap.Capability `json:"tun"`
		TunDegraded string            `json:"tun_degraded,omitempty"`
	}{KernelInfo: info, Tun: s.tunCap(), TunDegraded: s.tunDegradedReason(s.store.GetSettings())}
	c.JSON(http.StatusOK, gin.H{"data": data})
}

func (s *Server) getKernelReleases(c *gin.Context) {
	releases, err := s.kernelManager.FetchReleases()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 只返回版本号和名称，不返回完整的 assets
	type ReleaseInfo struct {
		TagName string `json:"tag_name"`
		Name    string `json:"name"`
	}

	result := make([]ReleaseInfo, len(releases))
	for i, r := range releases {
		result[i] = ReleaseInfo{
			TagName: r.TagName,
			Name:    r.Name,
		}
	}

	c.JSON(http.StatusOK, gin.H{"data": result})
}

func (s *Server) startKernelDownload(c *gin.Context) {
	var req struct {
		Version string `json:"version" binding:"required"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := s.kernelManager.StartDownload(req.Version); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "下载已开始"})
}

func (s *Server) getKernelProgress(c *gin.Context) {
	progress := s.kernelManager.GetProgress()
	c.JSON(http.StatusOK, gin.H{"data": progress})
}
