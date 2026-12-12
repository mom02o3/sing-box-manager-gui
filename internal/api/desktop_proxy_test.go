package api

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

type testDesktopProxyBackend struct {
	values         map[string]string
	failAfterFirst bool
}

func (*testDesktopProxyBackend) name() string { return "test" }

func (*testDesktopProxyBackend) plan(_ context.Context, address string) ([]proxySetting, error) {
	return []proxySetting{{Key: "address", Value: address}, {Key: "mode", Value: "manual"}}, nil
}

func (b *testDesktopProxyBackend) read(_ context.Context, settings []proxySetting) ([]proxySetting, error) {
	actual := make([]proxySetting, 0, len(settings))
	for _, setting := range settings {
		value, present := b.values[setting.Key]
		setting.Value, setting.Missing = value, !present
		actual = append(actual, setting)
	}
	return actual, nil
}

func (b *testDesktopProxyBackend) write(_ context.Context, settings []proxySetting) error {
	for _, setting := range settings {
		if setting.Missing {
			delete(b.values, setting.Key)
		} else {
			b.values[setting.Key] = setting.Value
		}
		if b.failAfterFirst {
			b.failAfterFirst = false
			return fmt.Errorf("settings write interrupted")
		}
	}
	return nil
}

func TestDesktopProxyRestoresAfterPartialWriteAndInterruptedSession(t *testing.T) {
	ctx := context.Background()
	backend := &testDesktopProxyBackend{values: map[string]string{"mode": "auto"}, failAfterFirst: true}
	state := desktopProxyState{backend: backend, path: filepath.Join(t.TempDir(), "restore.json")}
	const address = "127.0.0.1:12080"
	if err := state.enable(ctx, address); err == nil {
		t.Fatal("partially applied system proxy reported success")
	}
	if len(backend.values) != 1 || backend.values["mode"] != "auto" || state.status().Enabled {
		t.Fatalf("partial write was not reverted: %+v, %+v", backend.values, state.status())
	}
	if err := state.enable(ctx, address); err != nil {
		t.Fatal(err)
	}
	if got := state.status(); !got.Enabled || got.Address != address || backend.values["mode"] != "manual" {
		t.Fatalf("proxy not enabled: %+v, %+v", backend.values, got)
	}
	// A setting edited outside the app must survive recovery.
	backend.values["address"] = "127.0.0.1:9999"
	fresh := desktopProxyState{backend: backend, path: state.path}
	if err := fresh.restore(ctx); err != nil {
		t.Fatal(err)
	}
	if backend.values["address"] != "127.0.0.1:9999" || backend.values["mode"] != "auto" {
		t.Fatalf("original mode or independent edit lost: %+v", backend.values)
	}
	if _, err := os.Stat(state.path); !os.IsNotExist(err) {
		t.Fatalf("recovery journal not removed: %v", err)
	}
}

func TestDesktopSystemProxyUsesAppliedPortAndRestoresOnCoreStop(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, store.GetSettings().ConfigPath)
	if filepath.IsAbs(store.GetSettings().ConfigPath) {
		configPath = store.GetSettings().ConfigPath
	}
	server := NewDesktopServer(store, daemon.NewDesktopProcessManager("", configPath, dir), "sbm", 12345, "test", "session")
	backend := &testDesktopProxyBackend{values: map[string]string{"mode": "auto"}}
	server.desktopProxy = desktopProxyState{backend: backend, path: filepath.Join(dir, "restore.json")}
	process := &fakeProcess{path: configPath, running: true}
	server.processManager = process
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	if err := process.ApplyConfig([]byte(fmt.Sprintf(`{"inbounds":[{"type":"mixed","tag":"mixed-in","listen":"0.0.0.0","listen_port":%d}]}`, port))); err != nil {
		t.Fatal(err)
	}
	settings := store.GetSettings()
	settings.MixedPort = port%65535 + 1
	if settings.MixedPort == settings.WebPort || settings.MixedPort == settings.ClashAPIPort {
		settings.MixedPort = port%65530 + 2
	}
	if err := store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}

	cookie := &http.Cookie{Name: desktopCookieName, Value: "session"}
	const route = "/api/desktop/system-proxy"
	if w := request(server, "PUT", route, map[string]bool{"enabled": true}, nil, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated system proxy control: %d", w.Code)
	}
	if w := request(server, "GET", route, nil, cookie, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), listener.Addr().String()) {
		t.Fatalf("unexpected system proxy status: %d %s", w.Code, w.Body.String())
	}
	if w := request(server, "PUT", route, map[string]bool{"enabled": true}, cookie, ""); w.Code != http.StatusOK || backend.values["address"] != listener.Addr().String() {
		t.Fatalf("system proxy did not use the applied port: %d %s %+v", w.Code, w.Body.String(), backend.values)
	}
	if w := request(server, "POST", "/api/service/stop", nil, cookie, ""); w.Code != http.StatusOK || process.running || backend.values["mode"] != "auto" || backend.values["address"] != "" {
		t.Fatalf("system proxy remained set after stopping: %d %s %+v", w.Code, w.Body.String(), backend.values)
	}
	if w := request(server, "PUT", route, map[string]bool{"enabled": true}, cookie, ""); w.Code != http.StatusBadRequest || backend.values["mode"] != "auto" {
		t.Fatalf("enabled system proxy without running core: %d %s", w.Code, w.Body.String())
	}
}

func TestDesktopSystemProxyRestoresWhenAppliedPortChanges(t *testing.T) {
	backend := &testDesktopProxyBackend{values: map[string]string{"mode": "auto"}}
	server := testServer(t)
	server.desktopProxy = desktopProxyState{backend: backend, path: filepath.Join(t.TempDir(), "restore.json")}
	if err := server.desktopProxy.enable(context.Background(), "127.0.0.1:12080"); err != nil {
		t.Fatal(err)
	}
	process := &fakeProcess{path: server.resolvePath(server.store.GetSettings().ConfigPath), running: true}
	server.processManager = process
	if err := process.ApplyConfig([]byte(`{"inbounds":[{"type":"mixed","tag":"mixed-in","listen":"127.0.0.1","listen_port":22080}]}`)); err != nil {
		t.Fatal(err)
	}
	server.reconcileDesktopProxy(context.Background())
	if server.desktopProxy.status().Enabled || backend.values["mode"] != "auto" {
		t.Fatalf("proxy settings were not restored after an inbound change: %+v", backend.values)
	}
}
