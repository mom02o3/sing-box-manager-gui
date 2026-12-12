package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

const finalOutboundSettingsPath = "/api/settings/final-outbound"

func TestFinalOutboundOptionsAndSave(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	getOptions := func() finalOutboundInfo {
		t.Helper()
		w := request(s, http.MethodGet, finalOutboundSettingsPath, nil, cookie, "")
		if w.Code != http.StatusOK {
			t.Fatalf("options: %d %s", w.Code, w.Body.String())
		}
		var body struct{ Data finalOutboundInfo }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data
	}
	if w := request(s, http.MethodGet, finalOutboundSettingsPath, nil, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated options: %d", w.Code)
	}
	if got := getOptions(); !slices.Equal(got.Options, []string{"Proxy", "DIRECT"}) {
		t.Fatalf("empty installation options: %+v", got)
	}
	if err := s.store.AddSubscription(storage.Subscription{ID: "test", Enabled: true, Nodes: []storage.Node{
		{Tag: "测试节点", Type: "socks", Server: "192.0.2.10", ServerPort: 1080, Country: "HK"},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, filter := range []storage.Filter{
		{ID: "selected", Name: "家庭代理", Mode: "select", Enabled: true, NodeTags: []string{"测试节点"}},
		{ID: "disabled", Name: "已停用组", Mode: "select", Enabled: false},
		{ID: "empty", Name: "无匹配组", Mode: "select", Enabled: true, NodeTags: []string{"不存在"}},
	} {
		if err := s.store.AddFilter(filter); err != nil {
			t.Fatal(err)
		}
	}
	country := storage.GetCountryEmoji("HK") + " " + storage.GetCountryName("HK")
	if got := getOptions(); !slices.Equal(got.Options, []string{"Proxy", "DIRECT", country, "家庭代理"}) || got.ManagedBy != "" {
		t.Fatalf("unexpected configured options: %+v", got)
	}
	settings := s.store.GetSettings()
	settings.AutoApply = false
	for _, tag := range []string{"DIRECT", country, "家庭代理", "Proxy"} {
		settings.FinalOutbound = tag
		w := request(s, http.MethodPut, "/api/settings", settings, cookie, "")
		if w.Code != http.StatusOK || s.store.GetSettings().FinalOutbound != tag {
			t.Fatalf("save %q: %d %s", tag, w.Code, w.Body.String())
		}
	}
	settings.FinalOutbound = "已停用组"
	if w := request(s, http.MethodPut, "/api/settings", settings, cookie, ""); w.Code != http.StatusBadRequest || s.store.GetSettings().FinalOutbound != "Proxy" {
		t.Fatalf("invalid selection changed stored value: %d %s", w.Code, w.Body.String())
	}

	// A removed group may still be stored. An unrelated edit must not reset it.
	settings = s.store.GetSettings()
	settings.FinalOutbound = "旧分组"
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	settings.SubscriptionInterval++
	if w := request(s, http.MethodPut, "/api/settings", settings, cookie, ""); w.Code != http.StatusOK || s.store.GetSettings().FinalOutbound != "旧分组" {
		t.Fatalf("legacy value was not preserved: %d %s", w.Code, w.Body.String())
	}
}

func TestFinalOutboundReportsPolicyOverride(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	settings := s.store.GetSettings()
	settings.ImportedPolicy = &storage.ImportedPolicy{Final: "导入默认"}
	for _, tc := range []struct {
		plan              *storage.ProxyPlan
		managedBy, target string
	}{
		{nil, "imported_policy", "导入默认"},
		{&storage.ProxyPlan{Primary: "Proxy"}, "proxy_plan", "Proxy"},
	} {
		settings.ProxyPlan = tc.plan
		if err := s.store.UpdateSettings(settings); err != nil {
			t.Fatal(err)
		}
		w := request(s, http.MethodGet, finalOutboundSettingsPath, nil, cookie, "")
		var body struct{ Data finalOutboundInfo }
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || body.Data.ManagedBy != tc.managedBy || body.Data.Target != tc.target || len(body.Data.Options) != 0 {
			t.Fatalf("unexpected override: %d %+v", w.Code, body.Data)
		}
	}
}
