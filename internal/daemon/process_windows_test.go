package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/kernel"
	"golang.org/x/sys/windows"
)

func TestWindowsInstallKernelAndRestart(t *testing.T) {
	pm := newHelperManager(t)
	candidate := pm.singboxPath // TestMain implements the sing-box commands.
	pm.SetPaths(kernel.BinaryPath(pm.dataDir), pm.configPath)
	if err := pm.InstallKernel(candidate); err != nil {
		t.Fatal(err)
	}
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	pid := pm.GetPID()
	if err := pm.InstallKernel(candidate); err != nil {
		t.Fatal(err)
	}
	if newPID := pm.GetPID(); newPID <= 0 || newPID == pid {
		t.Fatalf("kernel was not restarted: %d -> %d", pid, newPID)
	}
	if _, err := os.Stat(pm.singboxPath + ".previous"); err != nil {
		t.Fatal(err)
	}
	if err := pm.CheckConfig([]byte(`{"inbounds":[{"type":"tun"}]}`)); err == nil {
		t.Fatal("Windows single-host mode accepted a TUN configuration")
	}
	if filepath.Ext(pm.singboxPath) != ".exe" {
		t.Fatal("Windows core binary path is missing the exe extension")
	}
}

func TestWindowsDesktopTunCanCheckWithoutAuthorizingStartup(t *testing.T) {
	pm := newHelperManager(t)
	pm.desktop = true
	config := []byte(`{"inbounds":[{"type":"tun"}]}`)
	if err := pm.CheckConfig(config); err != nil {
		t.Fatalf("TUN config check failed: %v", err)
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		if err := os.WriteFile(pm.configPath, config, 0600); err != nil {
			t.Fatal(err)
		}
		if err := pm.Start(); err == nil || !strings.Contains(err.Error(), "授权 TUN") {
			t.Fatalf("TUN startup without authorization returned %v", err)
		}
	}
}

func TestWindowsRollbackStartRejectsTun(t *testing.T) {
	pm := newHelperManager(t)
	if err := os.WriteFile(pm.configPath, []byte(`{"inbounds":[{"type":"tun"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := pm.start(); err == nil {
		t.Fatal("internal restart started an unsupported TUN configuration")
	}
	if pm.IsRunning() {
		t.Fatal("core started after rejecting the saved configuration")
	}
}
