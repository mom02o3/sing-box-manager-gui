package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/xiaobei/singbox-manager/internal/api"
	"github.com/xiaobei/singbox-manager/internal/ctl"
	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/kernel"
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/storage"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

var (
	Version                                   = "0.6.6" // build.sh 与发布流程通过 -ldflags 覆盖
	BuildTime                                 = "unknown"
	GitCommit                                 = "unknown"
	dataDir                                   string
	port                                      int
	listenHost, tlsCert, tlsKey, allowNetwork string
	allowInsecureHTTP                         bool
)

func init() {
	homeDir, _ := os.UserHomeDir()
	defaultDataDir := filepath.Join(homeDir, ".singbox-manager")
	if runtime.GOOS == "windows" && filepath.IsAbs(os.Getenv("LOCALAPPDATA")) {
		defaultDataDir = filepath.Join(os.Getenv("LOCALAPPDATA"), "singbox-manager")
	}
	flag.StringVar(&dataDir, "data", defaultDataDir, "数据目录")
	flag.IntVar(&port, "port", 9090, "Web 服务端口")
	flag.StringVar(&listenHost, "listen", "127.0.0.1", "Web 监听 IP（非回环地址默认要求 TLS）")
	flag.StringVar(&tlsCert, "tls-cert", "", "管理服务 TLS 证书路径")
	flag.StringVar(&tlsKey, "tls-key", "", "管理服务 TLS 私钥路径")
	flag.BoolVar(&allowInsecureHTTP, "allow-insecure-http", false, "允许非回环地址使用明文 HTTP（仅用于可信网络；配置证书时仍使用 HTTPS）")
	flag.StringVar(&allowNetwork, "allow-network", "", "允许访问管理服务的来源 CIDR，逗号分隔；空值不附加来源限制")
}

func main() {
	// sbm ctl 是 Agent API 客户端，不启动管理服务也不读取数据目录。
	if len(os.Args) > 1 && os.Args[1] == "ctl" {
		os.Exit(ctl.Main(os.Args[2:]))
	}
	if len(os.Args) == 4 && os.Args[1] == "--internal-log-relay" {
		if err := daemon.RunLogRelay(os.Args[2], os.Args[3]); err != nil {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--internal-desktop-tun" {
		if err := daemon.RunDesktopTunHelper(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "--internal-desktop-tun-stop" {
		if err := daemon.RunDesktopTunStopHelper(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	// 路由器内存有限：未显式设置 GOMEMLIMIT 时给运行时软上限，订阅解析等峰值后更积极回收。
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(96 << 20)
	}
	desktop := len(os.Args) > 1 && os.Args[1] == "--internal-desktop"
	if desktop {
		if len(os.Args) != 3 || !filepath.IsAbs(os.Args[2]) {
			fmt.Fprintln(os.Stderr, "桌面管理器需要绝对数据目录")
			os.Exit(2)
		}
		dataDir = os.Args[2]
	} else {
		flag.Parse()
	}
	if err := run(desktop); err != nil {
		fmt.Fprintf(os.Stderr, "启动管理器失败: %v\n", err)
		os.Exit(1)
	}
}

func validateListen(host string, port int, cert, key, networks string, allowHTTP bool) (string, []*net.IPNet, error) {
	ip := net.ParseIP(host)
	if ip == nil {
		return "", nil, fmt.Errorf("-listen 必须是明确的 IPv4 或 IPv6 地址")
	}
	if port < 1 || port > 65535 {
		return "", nil, fmt.Errorf("Web 端口必须在 1 到 65535 之间")
	}
	if (cert == "") != (key == "") {
		return "", nil, fmt.Errorf("-tls-cert 和 -tls-key 必须同时配置")
	}
	if !ip.IsLoopback() && cert == "" && !allowHTTP {
		return "", nil, fmt.Errorf("非本机监听必须配置 -tls-cert 和 -tls-key；可信网络可显式使用 -allow-insecure-http 允许明文 HTTP")
	}
	var allowed []*net.IPNet
	if networks != "" {
		for _, entry := range strings.Split(networks, ",") {
			_, network, err := net.ParseCIDR(strings.TrimSpace(entry))
			if err != nil {
				return "", nil, fmt.Errorf("-allow-network 含无效 CIDR")
			}
			allowed = append(allowed, network)
		}
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), allowed, nil
}

func run(desktop bool) error {
	const automaticDesktopAddress = "127.0.0.1:0"
	addr := automaticDesktopAddress
	var bootstrap *os.File
	if desktop {
		bootstrap = os.Stdout
		os.Stdout = os.Stderr
	}
	var allowed []*net.IPNet
	var err error
	if !desktop {
		addr, allowed, err = validateListen(listenHost, port, tlsCert, tlsKey, allowNetwork, allowInsecureHTTP)
		if err != nil {
			return err
		}
	}
	var certificate *tls.Certificate
	if tlsCert != "" {
		pair, err := tls.LoadX509KeyPair(tlsCert, tlsKey)
		if err != nil {
			return fmt.Errorf("无法加载管理服务 TLS 证书或私钥: %w", err)
		}
		certificate = &pair
	}
	dataDir, err = filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	// 数据目录属于其他用户时先给出可执行的修复建议（root 与用户级服务混用的常见后果）。
	if err := daemon.CheckDataDirOwner(dataDir); err != nil {
		return err
	}
	lock, err := daemon.AcquireInstanceLock(dataDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if resolved, err := filepath.EvalSymlinks(dataDir); err == nil {
		dataDir = resolved
	}
	execPath, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
		execPath = resolved
	}
	if err := logger.InitLogManager(dataDir); err != nil {
		return fmt.Errorf("初始化日志失败: %w", err)
	}
	logger.Printf("singbox-manager v%s", Version)
	logger.Printf("数据目录: %s", dataDir)
	openStore := storage.NewJSONStore
	if desktop {
		openStore = storage.NewDesktopJSONStore
	}
	store, err := openStore(dataDir)
	if err != nil {
		return fmt.Errorf("初始化存储失败: %w", err)
	}
	desktopTunAuthorization := desktop && (runtime.GOOS == "windows" || runtime.GOOS == "linux" || runtime.GOOS == "darwin")
	// 服务部署保留 TUN 意图：权限不足时按 mixed 降级运行并告警，权限恢复后自动生效。
	// 桌面模式不读持久化 TUN 状态，启动时由 api.reconcileDesktopTun 剥离 tun 入站。
	if !desktopTunAuthorization {
		if capability := tuncap.Detect(kernel.BinaryPath(dataDir)); !capability.Available {
			if settings := store.GetSettings(); settings.TunEnabled && settings.DeploymentRole != "gateway" {
				logger.Printf("当前进程无法创建 TUN（%s），本次以 mixed 代理降级运行；具备权限后自动恢复。%s", capability.Reason, capability.Hint)
			}
		}
	}
	configPath := filepath.Join(dataDir, "generated", "config.json")
	if desktop {
		settings := store.GetSettings()
		if settings.DeploymentRole != "desktop" || settings.Gateway.Enabled {
			return fmt.Errorf("桌面应用的数据目录须使用单机配置")
		}
		if settings.WebPort > 0 && settings.WebPort <= 65535 {
			addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(settings.WebPort))
		}
		configPath = settings.ConfigPath
		if !filepath.IsAbs(configPath) {
			configPath = filepath.Join(dataDir, configPath)
		}
	}
	var processManager *daemon.ProcessManager
	if desktop {
		processManager = daemon.NewDesktopProcessManager(kernel.BinaryPath(dataDir), configPath, dataDir)
		defer processManager.CloseDesktopTun()
	} else {
		processManager = daemon.NewProcessManager(kernel.BinaryPath(dataDir), configPath, dataDir)
	}
	// Bind before attempting to start the kernel, even in CLI mode.
	listener, err := net.Listen("tcp", addr)
	if err != nil && desktop && addr != automaticDesktopAddress {
		listener, err = net.Listen("tcp", automaticDesktopAddress)
	}
	if err != nil {
		return err
	}
	defer listener.Close()
	addr = listener.Addr().String()
	var server *api.Server
	var desktopSession string
	if desktop {
		desktopSession = rand.Text()
		server = api.NewDesktopServer(store, processManager, execPath, listener.Addr().(*net.TCPAddr).Port, Version, desktopSession)
	} else {
		launchdManager, err := daemon.NewLaunchdManager()
		if err != nil {
			logger.Printf("launchd 管理不可用: %v", err)
		}
		systemdManager, err := daemon.NewSystemdManager()
		if err != nil {
			logger.Printf("systemd 管理不可用: %v", err)
		}
		server = api.NewServer(store, processManager, launchdManager, systemdManager, execPath, port, Version)
	}
	if !server.AuthReady() {
		return fmt.Errorf("认证初始化失败，管理服务未启动；请检查数据目录中的认证文件权限和格式")
	}
	server.SetAllowedNetworks(allowed)
	httpServer, err := server.NewHTTPServer(addr, certificate)
	if err != nil {
		return fmt.Errorf("无法准备管理服务 TLS: %w", err)
	}
	// 先恢复未完成的发布和 Agent 变更，再启动调度和监听。
	if err := server.RecoverConfigPatchPublication(); err != nil {
		return fmt.Errorf("恢复补丁发布失败: %w", err)
	}
	// 已应用配置可能与归一化后的设置不一致（例如旧版本写入的 TUN 入站），启动前对齐一次。
	if !desktopTunAuthorization {
		if err := server.ReconcileStaleTunConfig(); err != nil {
			logger.Printf("校准 TUN 配置失败: %v", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if desktop {
		// On all platforms the parent owns the other end of stdin, including on crash.
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			stop()
		}()
		httpServer.BaseContext = func(net.Listener) context.Context { return ctx }
		defer func() {
			stop()
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpServer.Shutdown(shutdown)
			_ = httpServer.Close()
			if err := server.StopDesktopCore(); err != nil {
				logger.Printf("停止桌面内核或恢复系统代理失败: %v", err)
			}
			// 持有者与 sbm 同生命周期：退出时停掉并清理 pid 文件。
			if err := processManager.StopJail(); err != nil {
				logger.Printf("停止 jail 持有者失败: %v", err)
			}
		}()
		server.StartDesktopProxyMonitor(ctx)
	} else {
		server.RecoverAgentOperations()
		if _, err := os.Stat(filepath.Join(dataDir, "setup-token")); err == nil {
			logger.Printf("首次登录初始化令牌文件: %s", filepath.Join(dataDir, "setup-token"))
		}
	}
	startCore := func() {
		if err := server.StartConfiguredCore(); err != nil {
			logger.Printf("自动启动 sing-box 失败: %v", err)
		}
	}
	if !desktop {
		startCore()
	}
	server.StartScheduler()
	defer server.StopScheduler()
	scheme := "http"
	if certificate != nil {
		scheme = "https"
	} else if !net.ParseIP(listenHost).IsLoopback() {
		logger.Printf("警告：已启用 -allow-insecure-http，管理密码、会话和配置通过明文 HTTP 传输，请仅在可信网络使用")
	}
	logger.Printf("管理服务地址: %s://%s", scheme, addr)
	serveErrors := make(chan error, 1)
	go func() {
		if certificate != nil {
			serveErrors <- httpServer.ServeTLS(listener, "", "")
		} else {
			serveErrors <- httpServer.Serve(listener)
		}
	}()
	if desktop {
		// stdout is a private bootstrap pipe, never a log file or a WebView URL.
		// 桌面启动不再带 TUN，因此也不再在启动流程里要求授权。
		ready := struct {
			Address string `json:"address"`
			Session string `json:"session"`
		}{Address: addr, Session: desktopSession}
		if err := json.NewEncoder(bootstrap).Encode(ready); err != nil {
			return err
		}
		_ = bootstrap.Close()
		go startCore()
	}
	select {
	case err := <-serveErrors:
		if desktop && errors.Is(err, http.ErrServerClosed) && ctx.Err() != nil {
			return nil
		}
		return err
	case <-ctx.Done():
		if !desktop {
			logger.Printf("管理器退出，保留受管 sing-box 运行状态")
		}
		return nil
	}
}
