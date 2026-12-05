package api

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestSubscriptionProxyPull(t *testing.T) {
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "socks5://192.0.2.1:1080#direct")
	}))
	defer direct.Close()
	var proxyCalls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.String(); got != direct.URL+"/sub" {
			t.Errorf("proxy received URL %q", got)
		}
		w.Header().Set("Subscription-Userinfo", "total=100; download=10")
		fmt.Fprintf(w, "socks5://192.0.2.2:1080#proxy-%d", proxyCalls.Add(1))
	}))
	defer proxy.Close()

	s := testServer(t)
	cookie := setup(t, s)
	settings := s.store.GetSettings()
	settings.AutoApply = false
	proxyPort := proxy.Listener.Addr().(*net.TCPAddr).Port
	settings.MixedPort = proxyPort%65535 + 1
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	core := &fakeProcess{path: s.resolvePath(settings.ConfigPath), running: true}
	s.processManager = core
	config := fmt.Sprintf(`{"inbounds":[{"type":"mixed","tag":"mixed-in","listen":"0.0.0.0","listen_port":%d}]}`, proxyPort)
	if err := core.ApplyConfig([]byte(config)); err != nil {
		t.Fatal(err)
	}

	send := func(method, path string, data any, wantStatus int) []byte {
		t.Helper()
		w := request(s, method, path, data, cookie, "")
		if w.Code != wantStatus {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, wantStatus, w.Body.String())
		}
		return w.Body.Bytes()
	}
	assertSaved := func(id string, useProxy bool, node string) *storage.Subscription {
		t.Helper()
		sub := s.store.GetSubscription(id)
		if sub == nil || !sub.Enabled || sub.UseProxy != useProxy || sub.NodeCount != 1 || len(sub.Nodes) != 1 || sub.Nodes[0].Tag != node {
			t.Fatalf("unexpected subscription: %+v", sub)
		}
		return sub
	}

	var created struct {
		Data storage.Subscription `json:"data"`
	}
	raw := send("POST", "/api/subscriptions", map[string]any{"name": "main", "url": direct.URL + "/sub", "use_proxy": true}, http.StatusOK)
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}
	id := created.Data.ID
	path := "/api/subscriptions/" + id
	assertSaved(id, true, "proxy-1")

	send("PUT", path, map[string]any{"name": "renamed"}, http.StatusOK)
	sub := assertSaved(id, true, "proxy-1")
	if sub.Name != "renamed" || sub.Traffic == nil || sub.Traffic.Total != 100 {
		t.Fatalf("editing the subscription dropped saved metadata: %+v", sub)
	}
	store, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	if persisted := store.GetSubscription(id); persisted == nil || !persisted.UseProxy {
		t.Fatal("proxy option was not persisted")
	}

	send("POST", path+"/refresh", nil, http.StatusOK)
	assertSaved(id, true, "proxy-2")
	send("POST", "/api/subscriptions/refresh-all", nil, http.StatusOK)
	assertSaved(id, true, "proxy-3")

	core.running = false
	send("POST", path+"/refresh", nil, http.StatusInternalServerError)
	assertSaved(id, true, "proxy-3")
	send("PUT", path, map[string]any{"use_proxy": false}, http.StatusOK)
	assertSaved(id, false, "proxy-3")
	send("POST", path+"/refresh", nil, http.StatusOK)
	assertSaved(id, false, "direct")
}
