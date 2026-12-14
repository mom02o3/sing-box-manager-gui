package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

func tunUnavailable() tuncap.Capability {
	return tuncap.Capability{
		Reason: "当前进程没有创建 TUN 网卡所需的 CAP_NET_ADMIN 权限",
		Hint:   "sudo setcap cap_net_admin,cap_net_raw+ep /test/bin/sing-box",
	}
}

func tunAvailable() tuncap.Capability { return tuncap.Capability{Available: true} }

// 设置页靠这个接口判断按钮能否点击，能力字段缺失会导致界面退化成“永远可点”。
func TestKernelInfoReportsTunCapability(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)

	for _, tc := range []struct {
		name       string
		capability tuncap.Capability
	}{
		{name: "有权限", capability: tunAvailable()},
		{name: "无权限", capability: tunUnavailable()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.tunCapability = func() tuncap.Capability { return tc.capability }
			response := request(s, "GET", "/api/kernel/info", nil, cookie, "")
			var body struct {
				Data struct {
					Installed bool              `json:"installed"`
					Path      string            `json:"path"`
					OS        string            `json:"os"`
					Arch      string            `json:"arch"`
					Tun       tuncap.Capability `json:"tun"`
				} `json:"data"`
			}
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil {
				t.Fatal(response.Code, response.Body.String())
			}
			// 新增字段不能挤掉内核信息本身：设置页和 Agent 接口都读这些键。
			if body.Data.Path == "" || body.Data.OS == "" || body.Data.Arch == "" {
				t.Fatalf("内核信息字段缺失: %#v", body.Data)
			}
			if body.Data.Tun.Available != tc.capability.Available || body.Data.Tun.Reason != tc.capability.Reason {
				t.Fatalf("能力字段与探测结果不一致: %#v", body.Data.Tun)
			}
		})
	}
}

// 服务部署保留 TUN 意图：无权限时保存成功，但响应必须说明当前没有生效。
func TestSaveSettingsKeepsTunIntentWithoutPermission(t *testing.T) {
	s := testServer(t)
	s.tunCapability = func() tuncap.Capability { return tunUnavailable() }
	cookie := setup(t, s)

	initial := s.store.GetSettings()
	initial.TunEnabled = false
	if err := s.store.UpdateSettings(initial); err != nil {
		t.Fatal(err)
	}

	settings := s.store.GetSettings()
	settings.AutoApply = false
	settings.TunEnabled = true
	response := request(s, "PUT", "/api/settings", settings, cookie, "")
	if response.Code != 200 {
		t.Fatalf("无权限时无法保存 TUN 意图: %d %s", response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), "CAP_NET_ADMIN") {
		t.Fatalf("降级说明没有提到缺什么权限: %s", response.Body.String())
	}
	saved := s.store.GetSettings()
	if !saved.TunEnabled {
		t.Fatal("无权限时清掉了已保存的 TUN 意图")
	}
	// 保存意图必须同时开启内核自动启动，否则重启后没有进程按意图拉起内核。
	if !saved.AutoStartSingBox {
		t.Fatal("保存 TUN 意图时没有开启内核自动启动")
	}
	if s.tunDegradedReason(saved) == "" {
		t.Fatal("没有报告 TUN 降级原因")
	}
}

// 网关角色下 TUN 由辅助服务按自身能力创建，不能被管理器进程的权限影响。
func TestGatewayTunStateIgnoresLocalCapability(t *testing.T) {
	s := testServer(t)
	s.tunCapability = func() tuncap.Capability { return tunUnavailable() }

	gatewaySettings := s.store.GetSettings()
	gatewaySettings.DeploymentRole = "gateway"
	gatewaySettings.TunEnabled = true
	if warning := s.tunCapabilityWarning(gatewaySettings); warning != "" {
		t.Fatalf("网关角色被本地 TUN 权限误判为降级: %s", warning)
	}

	desktopSettings := s.store.GetSettings()
	desktopSettings.DeploymentRole = "desktop"
	desktopSettings.TunEnabled = true
	if warning := s.tunCapabilityWarning(desktopSettings); !strings.Contains(warning, "CAP_NET_ADMIN") {
		t.Fatalf("单机模式没有给出降级说明: %q", warning)
	}

	desktopSettings.TunEnabled = false
	if warning := s.tunCapabilityWarning(desktopSettings); warning != "" {
		t.Fatalf("关闭 TUN 时不该出现降级提示: %s", warning)
	}
}

// 网关页保存整份设置：切回单机时保留 TUN 意图并给出降级说明，角色本身照常保存。
func TestGatewaySettingsSaveKeepsTunIntent(t *testing.T) {
	s, _, _ := prepareGateway(t)
	s.tunCapability = func() tuncap.Capability { return tunUnavailable() }
	cookie := setup(t, s)

	gatewayForm := s.store.GetSettings()
	gatewayForm.TunEnabled = true
	if response := request(s, "PUT", "/api/gateway/settings", gatewayForm, cookie, ""); response.Code != 200 {
		t.Fatalf("网关角色被 TUN 权限误拦: %d %s", response.Code, response.Body.String())
	}

	desktopForm := s.store.GetSettings()
	desktopForm.DeploymentRole = "desktop"
	desktopForm.TunEnabled = true
	response := request(s, "PUT", "/api/gateway/settings", desktopForm, cookie, "")
	if response.Code != 200 || !strings.Contains(response.Body.String(), "CAP_NET_ADMIN") {
		t.Fatalf("切回单机时没有保留 TUN 意图或缺少降级说明: %d %s", response.Code, response.Body.String())
	}
	if s.store.GetSettings().DeploymentRole != "desktop" {
		t.Fatal("角色切换没有保存")
	}
}

func TestSaveSettingsAcceptsTunWithPermission(t *testing.T) {
	s := testServer(t)
	s.tunCapability = func() tuncap.Capability { return tunAvailable() }
	cookie := setup(t, s)

	settings := s.store.GetSettings()
	settings.AutoApply = false
	settings.TunEnabled = true
	if response := request(s, "PUT", "/api/settings", settings, cookie, ""); response.Code != 200 {
		t.Fatalf("有权限时拒绝了 TUN: %d %s", response.Code, response.Body.String())
	}
	if !s.store.GetSettings().TunEnabled {
		t.Fatal("有权限时的 TUN 设置没有保存")
	}
}

// 无权限时不阻止应用：渲染阶段按 mixed 降级，已应用配置里不能留下 tun 入站。
func TestApplyDegradesTunWithoutPermission(t *testing.T) {
	s := testServer(t)
	s.tunCapability = func() tuncap.Capability { return tunUnavailable() }
	settings := s.store.GetSettings()
	settings.TunEnabled = true
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	p := &fakeProcess{path: filepath.Join(s.store.GetDataDir(), "generated/config.json")}
	s.processManager = p
	if err := os.MkdirAll(filepath.Dir(p.path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.applyManagedConfig(); err != nil {
		t.Fatalf("无 TUN 权限时应用配置失败: %v", err)
	}
	raw, err := os.ReadFile(p.path)
	if err != nil {
		t.Fatal(err)
	}
	if p.applies != 1 || hasTunInbound(raw) {
		t.Fatalf("降级后的配置仍带 tun 入站: applies=%d config=%s", p.applies, raw)
	}
	if !s.store.GetSettings().TunEnabled {
		t.Fatal("降级时清掉了 TUN 意图")
	}
}

// 表单来自实际存储：TUN 置灰后普通设置保存不应被这个字段拦住。
func TestSettingFormSavesWithTunGreyed(t *testing.T) {
	s := testServer(t)
	s.tunCapability = func() tuncap.Capability { return tunUnavailable() }
	cookie := setup(t, s)

	stored := s.store.GetSettings()
	stored.AutoApply = false
	stored.TunEnabled = false
	if err := s.store.UpdateSettings(stored); err != nil {
		t.Fatal(err)
	}
	if response := request(s, "PUT", "/api/settings", s.store.GetSettings(), cookie, ""); response.Code != 200 {
		t.Fatalf("普通设置表单被拒绝: %d %s", response.Code, response.Body.String())
	}
}

// 旧版本可能留下带 tun 入站的已应用配置；启动时按当前设置重建，否则内核每次启动都会失败。
func TestReconcileRebuildsStaleTunConfig(t *testing.T) {
	s := testServer(t)
	s.tunCapability = func() tuncap.Capability { return tunUnavailable() }
	// 启动流程会先把保存的 TUN 关闭再调用这里；测试按同一顺序准备。
	stored := s.store.GetSettings()
	stored.TunEnabled = false
	if err := s.store.UpdateSettings(stored); err != nil {
		t.Fatal(err)
	}
	p := &fakeProcess{path: filepath.Join(s.store.GetDataDir(), "generated/config.json")}
	s.processManager = p
	if err := os.MkdirAll(filepath.Dir(p.path), 0700); err != nil {
		t.Fatal(err)
	}
	stale := `{"inbounds":[{"type":"mixed","tag":"mixed-in"},{"type":"tun","tag":"tun-in"}],"outbounds":[{"type":"direct","tag":"DIRECT"}]}`
	if err := os.WriteFile(p.path, []byte(stale), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileStaleTunConfig(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p.path)
	if err != nil {
		t.Fatal(err)
	}
	if p.applies != 1 || hasTunInbound(raw) {
		t.Fatalf("残留 TUN 配置没有被重建: applies=%d config=%s", p.applies, raw)
	}
}

// 补丁发布直接调用 ApplyConfig，同样不能绕过能力检查。
func TestConfigPatchApplyRefusesTunWithoutPermission(t *testing.T) {
	s := testServer(t)
	s.tunCapability = func() tuncap.Capability { return tunUnavailable() }
	settings := s.store.GetSettings()
	settings.TunEnabled = true
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	// 补丁候选自带 tun 入站时仍然要拒绝：它不是按当前能力渲染出来的配置。
	candidate := []byte(`{"inbounds":[{"type":"tun","tag":"tun-in"}],"outbounds":[]}`)
	status, err := s.applyConfigPatch(candidate, storage.ConfigPatch{}, storage.ConfigPatch{})
	if status != 400 || err == nil || !strings.Contains(err.Error(), "CAP_NET_ADMIN") {
		t.Fatalf("补丁发布没有因缺少 TUN 权限失败: status=%d err=%v", status, err)
	}
}
