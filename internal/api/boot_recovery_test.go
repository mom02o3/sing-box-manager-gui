package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/gateway"
)

func setBootSwitch(t *testing.T, s *Server, cookie *http.Cookie, mode string, enabled bool, code int) {
	t.Helper()
	w := request(s, "PUT", "/api/service/boot-recovery", map[string]any{"mode": mode, "enabled": enabled}, cookie, "")
	if w.Code != code {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestGatewayBootSwitchAndManualStop(t *testing.T) {
	s, p, _ := prepareGateway(t)
	s.bootID = func() string { return "first" }
	setBootSwitch(t, s, nil, "full", true, 401)
	cookie := setup(t, s)
	setBootSwitch(t, s, cookie, "full", true, 409)
	setBootSwitch(t, s, cookie, "dns", true, 400)
	setBootSwitch(t, s, cookie, "desktop", true, 400)
	if w := request(s, "POST", "/api/gateway/apply", nil, cookie, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	setBootSwitch(t, s, cookie, "full", true, 200)
	if !s.bootStatus(s.store.GetSettings()).Enabled {
		t.Fatal("boot recovery switch not saved")
	}
	if w := request(s, "POST", "/api/service/stop", nil, cookie, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if p.running || !s.bootStatus(s.store.GetSettings()).Paused {
		t.Fatal("manual stop not respected")
	}
	s.bootID = func() string { return "second" }
	s.RecoverStartup(context.Background())
	if p.running || !s.bootStatus(s.store.GetSettings()).Paused {
		t.Fatal("manual stop not respected across reboot")
	}
	if w := request(s, "POST", "/api/service/start", nil, cookie, ""); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if !p.running || s.bootStatus(s.store.GetSettings()).Paused {
		t.Fatal("manual start did not resume boot recovery")
	}
	// 同一次开机内进程退出，管理器重启不应再次拉起。
	p.running = false
	s.RecoverStartup(context.Background())
	if p.running {
		t.Fatal("same boot retried boot recovery")
	}
}

func TestStandaloneBootRecoveryStaysDisabled(t *testing.T) {
	s := testServer(t)
	s.platform = "linux"
	cookie := setup(t, s)
	settings := s.store.GetSettings()
	settings.DeploymentRole = "desktop"
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	p := &fakeProcess{path: filepath.Join(s.store.GetDataDir(), "generated/config.json")}
	s.processManager = p
	s.bootID = func() string { return "after" }
	// 即使存在遗留的完整网关开机记录，单机/桌面角色也不得自动恢复核心或接管。
	if err := s.saveBootRecord(bootRecord{bootStatus: bootStatus{Mode: "full", Enabled: true}, BootID: "before", Topology: "stale"}); err != nil {
		t.Fatal(err)
	}
	s.RecoverStartup(context.Background())
	if p.running {
		t.Fatal("standalone/desktop role started core through gateway boot recovery")
	}
	if status := s.bootStatus(settings); status.Enabled || status.Mode != "desktop" {
		t.Fatalf("standalone boot status exposed gateway record: %+v", status)
	}
	setBootSwitch(t, s, cookie, "full", true, 409)
}

func TestFullGatewayBootRecovery(t *testing.T) {
	for _, name := range []string{"reboot", "network delayed", "response lost", "manual stop", "rollback", "missing backup", "missing record", "changed config", "changed topology", "start failed", "same boot", "agent blocked", "preflight failed", "canceled", "canceled lost response"} {
		t.Run(name, func(t *testing.T) {
			s, p, g := prepareGateway(t)
			s.bootID = func() string { return "before" }
			cookie := setup(t, s)
			setBootSwitch(t, s, cookie, "full", true, 409)
			if w := request(s, "POST", "/api/gateway/apply", nil, cookie, ""); w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			setBootSwitch(t, s, cookie, "full", true, 200)
			if name == "rollback" {
				for _, action := range []string{"rollback", "apply"} {
					if w := request(s, "POST", "/api/gateway/"+action, nil, cookie, ""); w.Code != 200 {
						t.Fatal(w.Body.String())
					}
				}
				if s.bootStatus(s.store.GetSettings()).Enabled {
					t.Fatal("new takeover inherited previous opt-in")
				}
			}
			if name == "manual stop" {
				if w := request(s, "POST", "/api/service/stop", nil, cookie, ""); w.Code != 200 {
					t.Fatal(w.Body.String())
				}
			}
			backupPath := filepath.Join(s.store.GetDataDir(), "gateway-before.json")
			backup, err := os.ReadFile(backupPath)
			if err != nil {
				t.Fatal(err)
			}
			settings := s.store.GetSettings()
			settings.LogLevel = "debug"
			if err = s.store.UpdateSettings(settings); err != nil {
				t.Fatal(err)
			}
			p.running, g.applied, g.rebooted = false, false, true
			s.bootID = func() string { return "after" }
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch name {
			case "network delayed":
				g.waitNetwork = true
			case "response lost":
				g.failAfterApply = true
			case "missing backup":
				err = os.Remove(backupPath)
			case "missing record":
				err = os.Remove(filepath.Join(s.store.GetDataDir(), "gateway-active.json"))
			case "changed config":
				err = os.WriteFile(p.path, []byte(`{"inbounds":[{"type":"mixed"}]}`), 0600)
			case "changed topology":
				g.digest = "other"
			case "same boot":
				s.bootID = func() string { return "before" }
			case "agent blocked":
				s.agent.err = errors.New("blocked")
			case "start failed":
				p.failStart, g.restoreUpdateFirst = true, true
			case "preflight failed":
				g.resumeFailure = &gateway.Finding{Severity: "error", Code: "dhcp_port", Message: "DHCP 端口冲突 token=private-value"}
			case "canceled", "canceled lost response":
				g.cancel = cancel
				g.failAfterApply = name == "canceled lost response"
			}
			if err != nil {
				t.Fatal(err)
			}
			applies, checks := p.applies, p.checks
			if name == "network delayed" {
				if err = s.recoverBoot(ctx, false, 0); err != nil || g.fullResumes != 2 {
					t.Fatal("network retry", err)
				}
			} else {
				s.RecoverStartup(ctx)
			}
			want := name == "reboot" || name == "network delayed" || name == "response lost"
			if p.running != want || g.applied != want || p.applies != applies || g.resumes != 0 || !s.store.GetSettings().Gateway.Enabled {
				t.Fatalf("unexpected result: core=%+v helper=%+v status=%+v", p, g, s.bootStatus(settings))
			}
			if want && p.checks != checks+1 {
				t.Fatalf("expected one boot check before takeover, got %d", p.checks-checks)
			}
			if name == "start failed" && g.rollbackCount != 2 || strings.HasPrefix(name, "canceled") && (g.rollbackCount != 1 || g.rollbackCanceled) {
				t.Fatal("failed to withdraw this takeover")
			}
			if name == "preflight failed" {
				for _, path := range []string{"/api/service/status", "/api/gateway/status"} {
					w := request(s, "GET", path, nil, cookie, "")
					if w.Code != 200 || !strings.Contains(w.Body.String(), "DHCP 端口冲突") || strings.Contains(w.Body.String(), "private-value") || g.fullResumes != 1 {
						t.Fatal("missing or unsafe preflight reason", w.Body.String())
					}
				}
			}
			if name != "missing backup" {
				after, err := os.ReadFile(backupPath)
				if err != nil || !bytes.Equal(backup, after) {
					t.Fatal("lost restore point", err)
				}
			}
			resumes := g.fullResumes
			p.running = false
			s.RecoverStartup(context.Background())
			if p.running || g.fullResumes != resumes {
				t.Fatal("same boot retry")
			}
		})
	}
}
