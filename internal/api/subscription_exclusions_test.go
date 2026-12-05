package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestSharedSubscriptionExclusion(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	settings := s.store.GetSettings()
	settings.AutoApply = false
	settings.ProxyPlan = &storage.ProxyPlan{Primary: "Proxy", ManagedOnly: true, DefaultNode: "HK-default"}
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any, status int, output any) {
		t.Helper()
		w := request(s, method, path, body, cookie, "")
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		if output != nil {
			if err := json.Unmarshal(w.Body.Bytes(), output); err != nil {
				t.Fatal(err)
			}
		}
	}

	var preview struct {
		Data struct {
			Revision        string                        `json:"revision"`
			Subscriptions   []subscriptionExclusionImpact `json:"subscriptions"`
			ValidationError string                        `json:"validation_error"`
		}
	}
	var created struct{ Data storage.SubscriptionExclusion }
	req := subscriptionExclusionRequest{SubscriptionExclusion: storage.SubscriptionExclusion{
		Name: "服务提示", Keywords: []string{" notice ", "", "NOTICE"},
	}}
	call("POST", "/api/subscription-exclusions/preview", req, 200, &preview)
	req.Revision = preview.Data.Revision
	call("POST", "/api/subscription-exclusions", req, 200, &created)
	if created.Data.ID == "" || !slices.Equal(created.Data.Keywords, []string{"notice"}) {
		t.Fatalf("unexpected profile: %+v", created.Data)
	}
	profileURL := "/api/subscription-exclusions/" + created.Data.ID

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "socks5://192.0.2.9:1080#refreshed\nsocks5://192.0.2.10:1080#new-NOTICE")
	}))
	defer upstream.Close()
	node := func(tag string) storage.Node {
		return storage.Node{Tag: tag, Type: "socks", Server: "192.0.2.1", ServerPort: 1080, Country: "HK"}
	}
	for _, sub := range []storage.Subscription{
		{ID: "main", Name: "主订阅", Enabled: true, Nodes: []storage.Node{node("HK-default"), node("first-NOTICE")}},
		{ID: "second", Name: "备用订阅", URL: upstream.URL, Enabled: true, Nodes: []storage.Node{node("spare"), node("second-Notice")}},
		{ID: "independent", Name: "独立订阅", Enabled: true, Nodes: []storage.Node{node("independent-notice")}},
	} {
		if err := s.store.AddSubscription(sub); err != nil {
			t.Fatal(err)
		}
	}
	call("PUT", "/api/subscriptions/main", map[string]string{"exclusion_id": "unknown"}, 400, nil)
	for _, id := range []string{"main", "second"} {
		call("PUT", "/api/subscriptions/"+id, map[string]string{"exclusion_id": created.Data.ID}, 200, nil)
	}
	call("DELETE", profileURL, nil, 409, nil)
	call("POST", "/api/filters", map[string]any{"name": "自定义组", "mode": "selector", "all_nodes": true, "enabled": true}, 200, nil)

	assertConfigured := func(absent, present []string, groups ...string) {
		t.Helper()
		raw, err := s.buildData(s.store.Snapshot(), true)
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range absent {
			if strings.Contains(raw, tag) {
				t.Fatalf("excluded node %s is still in generated configuration", tag)
			}
		}
		for _, tag := range append(present, groups...) {
			if !strings.Contains(raw, tag) {
				t.Fatalf("missing expected outbounds entry %s", tag)
			}
		}
	}
	assertConfigured([]string{"first-NOTICE", "second-Notice"}, []string{"HK-default", "independent-notice"}, "GLOBAL", "Proxy", "自定义组")
	for _, node := range s.store.GetNodesByCountry("HK") {
		if node.Tag == "first-NOTICE" || node.Tag == "second-Notice" {
			t.Fatal("excluded node leaked into the country listing")
		}
	}
	reloaded, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	if sub := reloaded.GetSubscription("main"); sub.ExclusionID != created.Data.ID || len(sub.Nodes) != 2 {
		t.Fatalf("reference or original nodes not preserved: %+v", sub)
	}

	req.ID = created.Data.ID
	req.Keywords = []string{"notice", "default"}
	call("POST", "/api/subscription-exclusions/preview", req, 200, &preview)
	if len(preview.Data.Subscriptions) != 2 || len(preview.Data.Subscriptions[0].Excluded) != 2 ||
		!strings.Contains(preview.Data.ValidationError, "HK-default") {
		t.Fatalf("impact preview did not identify affected subscriptions and references: %+v", preview.Data)
	}
	req.Revision = preview.Data.Revision
	call("PUT", profileURL, req, 400, nil)
	assertConfigured([]string{"first-NOTICE"}, []string{"HK-default"})

	req.Keywords = []string{"notice", "spare"}
	preview.Data.ValidationError = ""
	call("POST", "/api/subscription-exclusions/preview", req, 200, &preview)
	req.Revision = preview.Data.Revision
	call("POST", "/api/subscriptions/second/refresh", nil, 200, nil)
	if len(s.store.GetSubscription("second").Nodes) != 2 {
		t.Fatal("refresh did not retain original nodes")
	}
	call("PUT", profileURL, req, 409, nil)
	assertConfigured([]string{"new-NOTICE"}, []string{"refreshed"})

	req.Keywords = []string{"refreshed"}
	call("POST", "/api/subscription-exclusions/preview", req, 200, &preview)
	req.Revision = preview.Data.Revision
	call("PUT", profileURL, req, 200, nil)
	assertConfigured([]string{"refreshed"}, []string{"first-NOTICE", "new-NOTICE"})

	for _, id := range []string{"main", "second"} {
		call("PUT", "/api/subscriptions/"+id, map[string]string{"exclusion_id": ""}, 200, nil)
	}
	call("DELETE", profileURL, nil, 200, nil)
	assertConfigured(nil, []string{"first-NOTICE", "new-NOTICE"})
}
