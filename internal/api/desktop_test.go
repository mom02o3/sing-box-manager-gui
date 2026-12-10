package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/storage"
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
