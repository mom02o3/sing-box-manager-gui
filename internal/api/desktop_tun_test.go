package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

// 桌面 TUN 是会话内开关：切换只改已应用配置，不写设置，重启后从关闭开始。
func TestDesktopTunToggleDoesNotPersistSetting(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "generated", "config.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(`{"inbounds":[{"type":"mixed","tag":"mixed-in"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	process := &fakeProcess{path: configPath}
	server.processManager = process
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{Available: true} }
	cookie := &http.Cookie{Name: desktopCookieName, Value: "session"}

	if w := request(server, "PUT", "/api/desktop/tun", map[string]bool{"enabled": true}, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("开启 TUN 失败: %d %s", w.Code, w.Body.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !hasTunInbound(raw) || !process.running {
		t.Fatalf("开启后配置或进程状态不对: running=%v config=%s", process.running, raw)
	}
	if store.GetSettings().TunEnabled {
		t.Fatal("桌面切换 TUN 时写入了设置")
	}

	if w := request(server, "PUT", "/api/desktop/tun", map[string]bool{"enabled": false}, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("关闭 TUN 失败: %d %s", w.Code, w.Body.String())
	}
	raw, err = os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if hasTunInbound(raw) {
		t.Fatalf("关闭后配置仍带 tun: %s", raw)
	}
	if store.GetSettings().TunEnabled {
		t.Fatal("关闭 TUN 时写入了设置")
	}
}

// 停止失败时不能把带 tun 的配置写回去，否则 TUN 会永远停留在开启状态。
type tunStopFailureProcess struct {
	*fakeProcess
}

func (p *tunStopFailureProcess) Restart() error { return errors.New("fixture: cannot stop TUN core") }

func TestDesktopTunStopFailureKeepsTunFreeConfig(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "generated", "config.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(`{"inbounds":[{"type":"mixed"},{"type":"tun","tag":"tun-in"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	process := &tunStopFailureProcess{fakeProcess: &fakeProcess{path: configPath, running: true}}
	server.processManager = process
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{Available: true} }
	cookie := &http.Cookie{Name: desktopCookieName, Value: "session"}

	w := request(server, "PUT", "/api/desktop/tun", map[string]bool{"enabled": false}, cookie, "")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "cannot stop TUN core") {
		t.Fatalf("停止失败没有如实返回: %d %s", w.Code, w.Body.String())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if hasTunInbound(raw) {
		t.Fatalf("停止失败后回滚成了带 tun 的配置: %s", raw)
	}
	if server.desktopTun.Load() {
		t.Fatal("停止失败后运行时开关仍为打开")
	}
}

// 桌面设置表单不读也不写 tun_enabled，避免清掉服务部署保存的意图。
func TestDesktopUpdateSettingsPreservesServiceTunIntent(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	stored := store.GetSettings()
	stored.TunEnabled = true
	if err := store.UpdateSettings(stored); err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	server.processManager = &fakeProcess{path: filepath.Join(dir, "config.json")}
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{Available: true} }
	cookie := &http.Cookie{Name: desktopCookieName, Value: "session"}

	form := *store.GetSettings()
	form.TunEnabled = false
	form.AutoApply = false
	if w := request(server, "PUT", "/api/settings", form, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("保存设置失败: %d %s", w.Code, w.Body.String())
	}
	if !store.GetSettings().TunEnabled {
		t.Fatal("桌面设置表单清掉了服务部署保存的 TUN 意图")
	}
	// 桌面渲染同样忽略该字段：只有运行时开关能带出 tun 入站。
	config, err := server.desktopTunConfig()
	if err != nil {
		t.Fatal(err)
	}
	if hasTunInbound([]byte(config)) {
		t.Fatalf("桌面渲染带上了持久化的 TUN: %s", config)
	}
}

// 启动时剥离上一次会话遗留的宿主 tun：既不自动接管流量，也不要求授权。
func TestDesktopStartupStripsAppliedTun(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	configPath := filepath.Join(dir, "generated", "config.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte(`{"inbounds":[{"type":"mixed"},{"type":"tun","tag":"tun-in"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	server.processManager = &fakeProcess{path: configPath}
	// 内核已安装（reconcile 只在内核存在时重建配置）。
	if err := os.MkdirAll(filepath.Dir(server.kernelManager.GetBinPath()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(server.kernelManager.GetBinPath(), []byte("stub"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := server.reconcileDesktopTun(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if hasTunInbound(raw) {
		t.Fatalf("启动时没有剥离遗留的 tun 入站: %s", raw)
	}
}

// TUN 不可用且无法申请授权时，状态接口要说明原因，界面据此禁用开关。
func TestDesktopTunStateReportsUnavailable(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	server.processManager = &fakeProcess{path: filepath.Join(dir, "config.json")}
	server.tunCapability = func() tuncap.Capability {
		return tuncap.Capability{Reason: "macOS 创建 utun 虚拟网卡并修改路由需要 root 权限"}
	}
	state := server.desktopTunState()
	if state.Enabled || state.Available || state.CanAuthorize {
		t.Fatalf("不可用状态报告错误: %#v", state)
	}
	if state.Reason == "" {
		t.Fatal("不可用状态没有给出原因")
	}
	// 可以申请授权时界面仍需允许点击。
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{CanAuthorize: true} }
	if state := server.desktopTunState(); !state.CanAuthorize {
		t.Fatalf("可授权状态没有报告 can_authorize: %#v", state)
	}
	// 未运行的桌面实例在没有内核身份信息时按运行时开关判断，避免把“关”显示成“开”。
	server.desktopTun.Store(true)
	server.processManager.(*fakeProcess).running = true
	if state := server.desktopTunState(); !state.Enabled {
		t.Fatalf("运行中的 TUN 没有报告为开启: %#v", state)
	}
}

// 关闭流程需要上下文：确认切换接口在授权取消时不会写入配置。
func TestDesktopTunCanceledAuthorizationKeepsConfig(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "generated", "config.json")
	if err := os.MkdirAll(filepath.Dir(configPath), 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"inbounds":[{"type":"mixed","tag":"mixed-in"}]}`)
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	server.processManager = &fakeProcess{path: configPath}
	// 需要授权但当前平台拿不到授权：直接失败，不能改动配置。
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{Reason: "需要 root 权限"} }

	if err := server.applyDesktopTunMode(context.Background(), true); err == nil {
		t.Fatal("无法授权时仍然开启了 TUN")
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(original) {
		t.Fatalf("授权失败改动了已应用配置: %s", raw)
	}
	if server.desktopTun.Load() {
		t.Fatal("授权失败后运行时开关仍为打开")
	}
}

// 管理器自身有 TUN 权限时内核是普通子进程，不能因为不是授权助手就显示成关闭。
func TestDesktopTunStateReportsPlainChildTun(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	server.processManager = &fakeProcess{path: filepath.Join(dir, "config.json"), running: true}
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{Available: true} }
	server.desktopTun.Store(true)
	if state := server.desktopTunState(); !state.Enabled {
		t.Fatalf("普通子进程的 TUN 内核没有报告为开启: %#v", state)
	}
}

// 补丁发布不应在 TUN 开关关闭时把宿主 tun 入站写进已应用配置。
func TestDesktopConfigPatchRejectsTunWhenOff(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, nil, "sbm", 12345, "test", "session")
	server.processManager = &fakeProcess{path: filepath.Join(dir, "config.json")}
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{Available: true} }

	candidate := []byte(`{"inbounds":[{"type":"tun","tag":"tun-in"}],"outbounds":[]}`)
	status, err := server.applyConfigPatch(candidate, storage.ConfigPatch{}, storage.ConfigPatch{})
	if status != http.StatusBadRequest || err == nil || !strings.Contains(err.Error(), "桌面 TUN") {
		t.Fatalf("TUN 关闭时补丁仍写入了 tun 入站: status=%d err=%v", status, err)
	}
}
