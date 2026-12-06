package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestCoreAutoStartPersistsWithoutApplyingSettings(t *testing.T) {
	s := testServer(t)
	p := &agentProcess{path: filepath.Join(s.store.GetDataDir(), "generated/config.json")}
	s.processManager = p
	cookie := setup(t, s)
	oldForm := s.store.GetSettings()
	if oldForm.AutoStartSingBox {
		t.Fatal("auto-start should be opt-in")
	}
	if err := s.StartConfiguredCore(); err != nil || p.starts != 0 {
		t.Fatalf("default attempted to start the core: %v", err)
	}

	if r := request(s, "PUT", "/api/settings/auto-start", map[string]bool{"enabled": true}, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if p.starts != 0 || p.applies != 0 {
		t.Fatal("saving the preference started the core or applied settings")
	}
	oldForm.AutoApply = false
	t.Cleanup(s.StopScheduler)
	if r := request(s, "PUT", "/api/settings", oldForm, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	reopened, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	if !reopened.GetSettings().AutoStartSingBox {
		t.Fatal("saving the old form overwrote the preference")
	}

	applied := `{"outbounds":[{"type":"direct","tag":"direct"}]}`
	if err := os.WriteFile(p.path, []byte(applied), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.StartConfiguredCore(); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := os.ReadFile(p.path); err != nil || string(raw) != applied || p.starts != 1 || p.applies != 0 {
		t.Fatalf("startup did not reuse the applied config: starts=%d, applies=%d, config=%s, err=%v", p.starts, p.applies, raw, err)
	}
	if r := request(s, "PUT", "/api/settings/auto-start", map[string]bool{"enabled": false}, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if s.store.GetSettings().AutoStartSingBox || !p.running {
		t.Fatal("disabling auto-start did not save or stopped the running core")
	}
}

func TestGatewayCoreAutoStartRequiresActiveGateway(t *testing.T) {
	s, p, g := prepareGateway(t)
	cookie := setup(t, s)
	if r := request(s, "POST", "/api/gateway/apply", nil, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if r := request(s, "PUT", "/api/settings/auto-start", map[string]bool{"enabled": true}, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	p.running, g.applied = false, false
	if err := s.StartConfiguredCore(); err == nil || p.running || g.applyCount != 1 {
		t.Fatalf("auto-start accepted missing gateway resources: running=%v, applies=%d, err=%v", p.running, g.applyCount, err)
	}
	g.applied = true
	if err := s.StartConfiguredCore(); err != nil || !p.running || g.applyCount != 1 {
		t.Fatalf("auto-start did not use the active gateway: running=%v, applies=%d, err=%v", p.running, g.applyCount, err)
	}
	if r := request(s, "POST", "/api/gateway/rollback", nil, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if !s.store.GetSettings().AutoStartSingBox {
		t.Fatal("gateway rollback overwrote the preference")
	}
}

// 新装实例应能直接配置 mixed 代理，不需要先重启管理器或保存网关草案。
func TestFreshInstallCanSaveDesktopProxySettings(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			s := testServer(t)
			s.platform = platform
			cookie := setup(t, s)
			response := request(s, "GET", "/api/settings", nil, cookie, "")
			var body struct {
				Data storage.Settings `json:"data"`
			}
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &body) != nil {
				t.Fatal("读取首次设置失败", response.Body.String())
			}
			body.Data.AutoApply = false
			body.Data.TunEnabled = false
			body.Data.AllowLAN = true
			body.Data.MixedPort = 22080
			response = request(s, "PUT", "/api/settings", body.Data, cookie, "")
			if response.Code != 200 {
				t.Fatal("新装实例的普通代理设置被拒绝", response.Code, response.Body.String())
			}
			reopened, err := storage.NewJSONStore(s.store.GetDataDir())
			if err != nil {
				t.Fatal(err)
			}
			for _, settings := range []*storage.Settings{s.store.GetSettings(), reopened.GetSettings()} {
				if settings.TunEnabled || !settings.AllowLAN || settings.MixedPort != 22080 || settings.DeploymentRole != "desktop" || settings.Gateway.Enabled {
					t.Fatal("设置未保存，或意外启用了网关")
				}
			}
		})
	}
}
