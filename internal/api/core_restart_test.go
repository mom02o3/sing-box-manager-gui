package api

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

// failingStartProcess 在前 failures 次启动失败，用来验证退避重试。
type failingStartProcess struct {
	*fakeProcess
	failures int
	attempts int
}

func (p *failingStartProcess) Start() error {
	p.attempts++
	if p.attempts <= p.failures {
		return errors.New("simulated start failure")
	}
	p.running = true
	return nil
}

func fastCoreRestartPolicy() coreRestartPolicy {
	return coreRestartPolicy{baseDelay: 5 * time.Millisecond, maxDelay: 10 * time.Millisecond, maxTries: 3, window: time.Minute, maxInWindow: 2}
}

// coreStateSnapshot 在 operationMu 下读取重启相关状态，避免和重启协程产生数据竞争。
func coreStateSnapshot(s *Server) (running, pending bool) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	return s.processManager.IsRunning(), s.coreRestart.pending
}

func waitCoreState(t *testing.T, s *Server, wantRunning bool, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if running, pending := coreStateSnapshot(s); running == wantRunning && !pending {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func TestUnexpectedCoreExitAutoRestarts(t *testing.T) {
	s := testServer(t)
	defer s.StopScheduler()
	p := &failingStartProcess{fakeProcess: &fakeProcess{path: filepath.Join(s.store.GetDataDir(), "generated", "config.json")}, failures: 1}
	s.processManager = p
	s.coreRestartPolicy = fastCoreRestartPolicy()
	if !s.store.GetSettings().AutoRestartSingBox {
		t.Fatal("自动重启默认应开启")
	}
	s.onCoreUnexpectedExit(4242, "exit status 1")
	if !waitCoreState(t, s, true, 2*time.Second) {
		t.Fatal("内核意外退出后没有自动重启")
	}
	s.operationMu.Lock()
	attempts := p.attempts
	s.operationMu.Unlock()
	if attempts != 2 {
		t.Fatalf("首次启动失败后没有退避重试: attempts=%d", attempts)
	}
}

func TestUnexpectedCoreExitWithoutSettingDoesNotRestart(t *testing.T) {
	s := testServer(t)
	p := &fakeProcess{path: filepath.Join(s.store.GetDataDir(), "generated", "config.json")}
	s.processManager = p
	s.coreRestartPolicy = fastCoreRestartPolicy()
	settings := s.store.GetSettings()
	settings.AutoRestartSingBox = false
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	s.onCoreUnexpectedExit(4242, "exit status 1")
	time.Sleep(50 * time.Millisecond)
	if running, pending := coreStateSnapshot(s); running || pending {
		t.Fatalf("关闭自动重启后仍排程或启动了内核: running=%v pending=%v", running, pending)
	}
}

// 用户点停止后，已经排队的自动重启必须失效，不能把内核又拉起来。
func TestUserStopCancelsPendingCoreRestart(t *testing.T) {
	s := testServer(t)
	p := &fakeProcess{path: filepath.Join(s.store.GetDataDir(), "generated", "config.json")}
	s.processManager = p
	s.coreRestartPolicy = coreRestartPolicy{baseDelay: 80 * time.Millisecond, maxDelay: 80 * time.Millisecond, maxTries: 3, window: time.Minute, maxInWindow: 3}
	cookie := setup(t, s)
	s.onCoreUnexpectedExit(4242, "exit status 1")
	if r := request(s, "POST", "/api/service/stop", nil, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	time.Sleep(250 * time.Millisecond)
	if running, pending := coreStateSnapshot(s); running || pending {
		t.Fatalf("用户停止后仍自动启动了内核: running=%v pending=%v", running, pending)
	}
}

// 启动后立即崩溃的循环不能无限重启：窗口内成功重启达到上限后不再排程。
func TestCoreRestartStopsAfterRepeatedCrashes(t *testing.T) {
	s := testServer(t)
	p := &fakeProcess{path: filepath.Join(s.store.GetDataDir(), "generated", "config.json")}
	s.processManager = p
	s.coreRestartPolicy = fastCoreRestartPolicy()
	now := time.Now()
	s.coreRestart.history = []time.Time{now, now}
	s.onCoreUnexpectedExit(4242, "exit status 1")
	time.Sleep(50 * time.Millisecond)
	if running, pending := coreStateSnapshot(s); running || pending {
		t.Fatalf("连续崩溃达到上限后仍在重启: running=%v pending=%v", running, pending)
	}
}

// 自动重启开关独立保存，不被常规设置表单覆盖，关闭状态要能落盘。
func TestCoreAutoRestartSettingPersistsWithoutApplyingSettings(t *testing.T) {
	s := testServer(t)
	p := &agentProcess{path: filepath.Join(s.store.GetDataDir(), "generated", "config.json")}
	s.processManager = p
	cookie := setup(t, s)
	if !s.store.GetSettings().AutoRestartSingBox {
		t.Fatal("自动重启默认应开启")
	}
	if r := request(s, "PUT", "/api/settings/auto-restart", map[string]bool{"enabled": false}, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if s.store.GetSettings().AutoRestartSingBox {
		t.Fatal("关闭自动重启没有保存")
	}
	if p.starts != 0 || p.applies != 0 {
		t.Fatal("保存开关触发了启动或应用")
	}
	oldForm := s.store.GetSettings()
	oldForm.AutoApply = false
	t.Cleanup(s.StopScheduler)
	if r := request(s, "PUT", "/api/settings", oldForm, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if s.store.GetSettings().AutoRestartSingBox {
		t.Fatal("保存常规设置覆盖了自动重启开关")
	}
	reopened, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	if reopened.GetSettings().AutoRestartSingBox {
		t.Fatal("关闭状态没有落盘（被默认值还原）")
	}
	if r := request(s, "PUT", "/api/settings/auto-restart", map[string]bool{"enabled": true}, cookie, ""); r.Code != 200 {
		t.Fatal(r.Code, r.Body.String())
	}
	if !s.store.GetSettings().AutoRestartSingBox {
		t.Fatal("重新开启自动重启没有保存")
	}
}
