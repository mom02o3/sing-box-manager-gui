package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/storage"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

func TestDesktopSessionAndServerOnlyRoutes(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	pm := daemon.NewProcessManager("", filepath.Join(dir, "generated", "config.json"), dir)
	server := NewDesktopServer(store, pm, "sbm", 12345, "test", "session-from-the-launcher")
	request := func(method, path, cookie string) int {
		req := httptest.NewRequest(method, "http://127.0.0.1:12345"+path, nil)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: desktopCookieName, Value: cookie})
		}
		result := httptest.NewRecorder()
		server.router.ServeHTTP(result, req)
		return result.Code
	}
	for _, tc := range []struct {
		method, path, cookie string
		want                 int
	}{
		{"GET", "/api/settings", "", http.StatusUnauthorized},
		{"GET", "/api/monitor/logs/stream", "old-session", http.StatusUnauthorized},
		{"GET", "/api/settings", "session-from-the-launcher", http.StatusOK},
		{"GET", "/api/desktop/tun", "session-from-the-launcher", http.StatusOK},
		{"PUT", "/api/desktop/tun", "", http.StatusUnauthorized},
		{"POST", "/api/desktop/tun/authorize", "", http.StatusUnauthorized},
		{"GET", "/api/gateway/status", "session-from-the-launcher", http.StatusNotFound},
		{"GET", "/api/daemon/status", "session-from-the-launcher", http.StatusNotFound},
		{"POST", "/api/auth/login", "", http.StatusNotFound},
	} {
		if got := request(tc.method, tc.path, tc.cookie); got != tc.want {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.path, got, tc.want)
		}
	}
	for _, name := range []string{"auth.json", "setup-token"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("desktop should not create %s: %v", name, err)
		}
	}
}

func TestDesktopTrayTunChangesOnlyAppliedTunInbound(t *testing.T) {
	raw := []byte(`{"inbounds":[{"type":"mixed","listen_port":12080}],"route":{"final":"DIRECT","auto_detect_interface":true}}`)
	enabled, err := toggleAppliedTun(raw, true, "sing-box version 1.14.1")
	if err != nil || !hasTunInbound(enabled) {
		t.Fatalf("enable TUN: %v, %s", err, enabled)
	}
	disabled, err := toggleAppliedTun(enabled, false, "")
	if err != nil {
		t.Fatal(err)
	}
	var originalJSON, disabledJSON bytes.Buffer
	if err := json.Compact(&originalJSON, raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Compact(&disabledJSON, disabled); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(originalJSON.Bytes(), disabledJSON.Bytes()) {
		t.Fatalf("toggle changed unrelated applied config: %s", disabled)
	}
}

func TestDesktopTrayStartsPreviouslyAppliedTun(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "generated", "config.json")
	raw := []byte(`{"inbounds":[{"type":"tun"}]}`)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	server := NewDesktopServer(store, daemon.NewDesktopProcessManager("", path, dir), "sbm", 12345, "test", "session")
	process := &fakeProcess{path: path}
	server.processManager = process
	server.tunCapability = func() tuncap.Capability { return tuncap.Capability{Available: true} }
	cookie := &http.Cookie{Name: desktopCookieName, Value: "session"}
	if w := request(server, "GET", "/api/desktop/tun", nil, cookie, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("stopped core reported active TUN: %d %s", w.Code, w.Body.String())
	}
	if w := request(server, "PUT", "/api/desktop/tun", map[string]bool{"enabled": true}, cookie, ""); w.Code != http.StatusOK || !process.running || process.applies != 0 {
		t.Fatalf("tray did not start the saved TUN config: %d %s", w.Code, w.Body.String())
	}
	if w := request(server, "GET", "/api/desktop/tun", nil, cookie, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("running TUN core not reported active: %d %s", w.Code, w.Body.String())
	}
}
