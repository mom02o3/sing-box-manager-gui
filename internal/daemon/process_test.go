package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/xiaobei/singbox-manager/internal/fileutil"
)

func TestRecoveryRejectsUnrelatedPID(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "singbox.pid"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	pm := NewProcessManager(filepath.Join(dir, "sing-box"), filepath.Join(dir, "config.json"), dir)
	if pm.IsRunning() {
		t.Fatal("unrelated process from stale PID file was adopted")
	}
}

// TestMain 同一个测试二进制可充当隔离的 sing-box 子进程，不访问实际网络配置。
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "--manager-fixture" {
		exe, _ := os.Executable()
		pm := NewProcessManager(exe, filepath.Join(os.Args[2], "config.json"), os.Args[2])
		pm.healthWindow = 60 * time.Millisecond
		if err := pm.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) == 4 && os.Args[1] == "--internal-log-relay" {
		if err := RunLogRelay(os.Args[2], os.Args[3]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}

	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("sing-box version 1.14.1")
		os.Exit(0)
	}
	if len(os.Args) == 4 && (os.Args[1] == "run" || os.Args[1] == "check") && os.Args[2] == "-c" {
		raw, err := os.ReadFile(os.Args[3])
		if err != nil {
			os.Exit(2)
		}
		var cfg map[string]any
		if json.Unmarshal(raw, &cfg) != nil || cfg["reject"] == true {
			fmt.Fprintln(os.Stderr, "invalid config")
			os.Exit(3)
		}
		if os.Args[1] == "check" {
			os.Exit(0)
		}
		if cfg["crash"] == true {
			time.Sleep(20 * time.Millisecond)
			if reason, ok := cfg["fatal"].(string); ok {
				fmt.Fprintf(os.Stderr, "\x1b[31mFATAL\x1b[0m[0000] %s %v\n", reason, cfg["password"])
			}
			os.Exit(4)
		}
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGTERM, os.Interrupt)
		if cfg["emit_log"] == true {
			ticker := time.NewTicker(20 * time.Millisecond)
			for {
				select {
				case <-ch:
					os.Exit(0)
				case <-ticker.C:
					fmt.Fprintln(os.Stderr, "tick", cfg["password"])
				}
			}
		}
		<-ch
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newHelperManager(t *testing.T) *ProcessManager {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := fileutil.PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pm := NewProcessManager(exe, filepath.Join(dir, "config.json"), dir)
	pm.healthWindow = 60 * time.Millisecond
	pm.healthTimeout = 250 * time.Millisecond
	if err := os.WriteFile(pm.configPath, []byte(`{"marker":"old"}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pm.Stop(); err != nil {
			t.Error(err)
		}
	})
	return pm
}

func TestApplyCheckFailurePreservesFileAndRunningProcess(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	pid := pm.GetPID()
	if err := pm.ApplyConfig([]byte(`{"reject":true}`)); err == nil {
		t.Fatal("expected failed validation")
	}
	raw, _ := os.ReadFile(pm.configPath)
	if string(raw) != `{"marker":"old"}` || !pm.IsRunning() || pm.GetPID() != pid {
		t.Fatalf("validation changed live instance: %s", raw)
	}
}

func TestApplyRollsBackFailedStartupAndRestartsOldConfig(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	if err := pm.ApplyConfig([]byte(`{"crash":true}`)); err == nil {
		t.Fatal("expected failed health check")
	}
	raw, _ := os.ReadFile(pm.configPath)
	backup, _ := os.ReadFile(pm.configPath + ".previous")
	if string(raw) != `{"marker":"old"}` || string(backup) != string(raw) || !pm.IsRunning() {
		t.Fatalf("rollback incomplete: current=%s backup=%s running=%v", raw, backup, pm.IsRunning())
	}
}

func TestApplyConfigAndStartPreservesStoppedStateOnFailure(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.ApplyConfigAndStart([]byte(`{"crash":true}`)); err == nil {
		t.Fatal("expected candidate startup to fail")
	}
	raw, err := os.ReadFile(pm.configPath)
	if err != nil || string(raw) != `{"marker":"old"}` || pm.IsRunning() {
		t.Fatalf("rollback did not restore the stopped core: config=%q, err=%v", raw, err)
	}
	if err := pm.ApplyConfigAndStart([]byte(`{"marker":"new"}`)); err != nil || !pm.IsRunning() {
		t.Fatalf("valid config did not start the stopped core: %v", err)
	}
}

func TestRestoreConfigKeepsPreviousVersion(t *testing.T) {
	pm := newHelperManager(t)
	original := []byte(`{"marker":"old"}`)
	if err := pm.ApplyConfig([]byte(`{"marker":"candidate"}`)); err != nil {
		t.Fatal(err)
	}
	if err := pm.RestoreConfig(original); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{pm.configPath, pm.configPath + ".previous"} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, original) {
			t.Fatalf("restore left candidate in %s: %s, %v", path, got, err)
		}
	}
}

func TestApplyStoppedIsAtomicPrivateAndDoesNotStart(t *testing.T) {
	pm := newHelperManager(t)
	candidate := []byte(`{"marker":"new","password":"very-secret"}`)
	if err := pm.CheckConfig(candidate); err != nil {
		t.Fatal(err)
	}
	old, _ := os.ReadFile(pm.configPath)
	if string(old) != `{"marker":"old"}` {
		t.Fatal("preview changed config")
	}
	if err := pm.ApplyConfig(candidate); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(pm.configPath)
	if err := fileutil.CheckPrivateFile(pm.configPath); string(raw) != string(candidate) || err != nil || pm.IsRunning() {
		t.Fatalf("unexpected apply state: %s %v", raw, err)
	}
	matches, _ := filepath.Glob(filepath.Join(pm.dataDir, ".candidate-*"))
	if len(matches) != 0 {
		t.Fatal("candidate secret files remain")
	}
}

func TestIdentityRejectsChangedStartTime(t *testing.T) {
	pm := newHelperManager(t)
	id := processIdentity{PID: 123, Created: 1, Executable: pm.singboxPath, Config: pm.configPath, Directory: pm.dataDir}
	pm.identity = id
	pm.inspect = func(int) (processIdentity, error) { changed := id; changed.Created++; return changed, nil }
	if pm.IsRunning() || pm.GetPID() != 0 {
		t.Fatal("reused PID was considered managed")
	}
	if err := pm.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryRequiresExactPathsAndStartTime(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	restored := NewProcessManager(pm.singboxPath, pm.configPath, pm.dataDir)
	if !restored.IsRunning() || restored.GetPID() != pm.GetPID() {
		t.Fatal("matching instance was not recovered")
	}
	// 不同配置不能通过同一个 PID 文件接管。
	other := NewProcessManager(pm.singboxPath, filepath.Join(pm.dataDir, "different.json"), pm.dataDir)
	if other.IsRunning() {
		t.Fatal("different config adopted same process")
	}
	if !pm.IsRunning() {
		t.Fatal("unrelated recovery killed the running instance")
	}
}

func TestApplyTransactionsSerialize(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errors := make(chan error, 2)
	for _, raw := range []string{`{"marker":"a"}`, `{"marker":"b"}`} {
		wg.Add(1)
		go func(raw string) { defer wg.Done(); errors <- pm.ApplyConfig([]byte(raw)) }(raw)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(pm.configPath)
	previous, _ := os.ReadFile(pm.configPath + ".previous")
	if !pm.IsRunning() || string(raw) == string(previous) || !json.Valid(previous) {
		t.Fatalf("inconsistent serialized result: %s / %s", raw, previous)
	}
}

func TestHealthFailureRestoresOriginalConfiguration(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	// 明确存在 Clash API 配置时，即使进程存活也必须等其本地 API 就绪。
	if err := pm.ApplyConfig([]byte(`{"experimental":{"clash_api":{"external_controller":"127.0.0.1:1"}}}`)); err == nil {
		t.Fatal("missing Clash health endpoint accepted")
	}
	if !pm.IsRunning() {
		t.Fatal("old process was not recovered")
	}
}

func TestConfigSecretsAreRedacted(t *testing.T) {
	redact := configRedactor([]byte(`{"outbounds":[{"password":"super-secret","uuid":"node-uuid","private_key":"key-value"}],"experimental":{"clash_api":{"secret":"api-secret"}}}`))
	got := redact("super-secret node-uuid key-value api-secret")
	if strings.Contains(got, "secret") || strings.Contains(got, "uuid") || strings.Contains(got, "key-value") {
		t.Fatalf("secret remains: %s", got)
	}
}

func TestConfigSecretsRedactOverlappingAndEscaped(t *testing.T) {
	redact := configRedactor([]byte(`{"outbounds":[{"password":"abc"},{"password":"abc-long"},{"token":"a\"b<c"}]}`))
	got := redact(`x abc-long y abc z "a\"b\u003cc" w a"b<c`)
	if strings.Contains(got, "abc") || strings.Contains(got, "-long") || strings.Contains(got, "b<c") || strings.Contains(got, `\u003c`) {
		t.Fatalf("secret remains: %s", got)
	}
	if same := configRedactor([]byte(`{}`))("plain"); same != "plain" {
		t.Fatal(same)
	}
}

func TestKernelHealthFailureRestoresOldBinaryAndProcess(t *testing.T) {
	pm := newHelperManager(t)
	source, err := os.ReadFile(pm.singboxPath)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(pm.dataDir, "bin", "sing-box")
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, source, 0755); err != nil {
		t.Fatal(err)
	}
	pm.SetPaths(target, pm.configPath)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(pm.dataDir, "candidate")
	script := "#!/bin/sh\ncase \"$1\" in\nversion) printf 'sing-box version 1.14.1\\n';;\ncheck) exit 0;;\nrun) exit 1;;\nesac\n"
	if err := os.WriteFile(candidate, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if err := pm.InstallKernel(candidate); err == nil {
		t.Fatal("expected candidate runtime failure")
	}
	restored, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(source, restored) || !pm.IsRunning() {
		t.Fatal("old kernel and process were not restored")
	}
	backup, err := os.ReadFile(target + ".previous")
	if err != nil || !bytes.Equal(backup, source) {
		t.Fatal("old kernel backup not retained")
	}
}

func TestKernelCandidateConfigCheckFailureDoesNotStopExistingInstance(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	pid := pm.GetPID()
	candidate := filepath.Join(pm.dataDir, "candidate")
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then printf 'sing-box version 1.14.1\\n'; else exit 1; fi\n"
	if err := os.WriteFile(candidate, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if err := pm.InstallKernel(candidate); err == nil {
		t.Fatal("accepted incompatible candidate")
	}
	if !pm.IsRunning() || pm.GetPID() != pid {
		t.Fatal("validation failure stopped existing instance")
	}
}

func TestStaleMonitorDoesNotDeleteNewIdentityFile(t *testing.T) {
	pm := newHelperManager(t)
	old := processIdentity{PID: 1, Created: 100, Executable: pm.singboxPath, Config: pm.configPath, Directory: pm.dataDir}
	next := old
	next.PID = 2
	next.Created = 200
	pm.identity = old
	if err := pm.saveIdentity(next); err != nil {
		t.Fatal(err)
	}
	pm.clearIdentity(old)
	raw, err := os.ReadFile(pm.pidFile)
	if err != nil {
		t.Fatal("stale observer deleted new identity", err)
	}
	var saved processIdentity
	if err := json.Unmarshal(raw, &saved); err != nil || saved != next {
		t.Fatal("new identity changed")
	}
}

func TestManagedProcessPathsWithSpaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "代理 data with spaces")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pm := NewProcessManager(exe, filepath.Join(dir, "config with spaces.json"), dir)
	pm.healthWindow = 60 * time.Millisecond
	pm.healthTimeout = time.Second
	if err := os.WriteFile(pm.configPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pm.Stop(); err != nil {
			t.Error(err)
		}
	})
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	if !pm.IsRunning() {
		t.Fatal("cannot identify paths with spaces")
	}
}

func TestPathChangeCannotRedirectLiveApply(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	pid := pm.GetPID()
	other := filepath.Join(pm.dataDir, "other.json")
	pm.SetConfigPath(other)
	if err := pm.ApplyConfig([]byte(`{}`)); err == nil {
		t.Fatal("path change redirected live transaction")
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatal("unexpected config file created")
	}
	if pm.GetPID() != pid {
		t.Fatal("original instance was stopped")
	}
}

func TestReloadDoesNotStartStoppedInstance(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Reload(); err == nil {
		t.Fatal("reload unexpectedly accepted stopped instance")
	}
	if pm.IsRunning() {
		t.Fatal("reload started stopped instance")
	}
}

func TestManagerExitKeepsKernelAndDetachedRedactedLogging(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := fileutil.PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"emit_log":true,"password":"relay-private-secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	// 独立管理器子进程正常退出，测试进程随后恢复同一个仍运行的内核。
	if out, err := exec.Command(executable, "--manager-fixture", dir).CombinedOutput(); err != nil {
		t.Fatalf("manager fixture failed: %v %s", err, out)
	}
	pm := NewProcessManager(executable, filepath.Join(dir, "config.json"), dir)
	t.Cleanup(func() {
		if err := pm.Stop(); err != nil {
			t.Error(err)
		}
	})
	if !pm.IsRunning() {
		t.Fatal("kernel stopped when its manager exited")
	}
	first, err := os.Stat(filepath.Join(dir, "logs", "singbox.log"))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(160 * time.Millisecond)
	later, err := os.Stat(filepath.Join(dir, "logs", "singbox.log"))
	if err != nil {
		t.Fatal(err)
	}
	if later.Size() <= first.Size() || !pm.IsRunning() {
		t.Fatal("logging stopped or killed detached kernel")
	}
	logs, err := os.ReadFile(filepath.Join(dir, "logs", "singbox.log"))
	if err != nil {
		t.Fatal(err)
	}
	if err := fileutil.CheckPrivateFile(filepath.Join(dir, "logs", "singbox.log")); strings.Contains(string(logs), "relay-private-secret") || !strings.Contains(string(logs), "[REDACTED]") || err != nil {
		t.Fatalf("unsafe detached logs: %s / %v", logs, err)
	}
}

// 复核身份时读不到进程信息（如 macOS 上 lsof/ps 超时）不能当作内核已退出：
// 否则仍在转发流量的实例会被静默放弃，状态显示未运行、停止无效、配置应用也不再重启它。
func TestTransientInspectFailureKeepsTrackedInstance(t *testing.T) {
	pm := newHelperManager(t)
	id := processIdentity{PID: os.Getpid(), Created: 42, Executable: pm.singboxPath, Config: pm.configPath, Directory: pm.dataDir}
	pm.identity = id
	if err := pm.saveIdentity(id); err != nil {
		t.Fatal(err)
	}
	pm.inspect = func(int) (processIdentity, error) {
		return processIdentity{}, errors.New("lsof: 暂时无法读取进程信息")
	}
	if !pm.IsRunning() || pm.GetPID() != id.PID {
		t.Fatal("暂时无法核实时把仍在运行的内核判定为未运行")
	}
	if pm.currentIdentity() != id {
		t.Fatal("暂时无法核实时清掉了进程身份")
	}
	if _, err := os.Stat(pm.pidFile); err != nil {
		t.Fatalf("暂时无法核实时删掉了身份文件: %v", err)
	}
	err := pm.Stop()
	if err == nil || !strings.Contains(err.Error(), "无法核实") {
		t.Fatalf("暂时无法核实却被当成停止成功: %v", err)
	}
	if pm.currentIdentity() != id {
		t.Fatal("停止失败后丢了进程身份")
	}
	// 清理：让 cleanup 的 Stop 看到已停止状态，避免对测试进程自身发信号。
	pm.clearIdentity(id)
	pm.inspect = func(int) (processIdentity, error) { return processIdentity{}, errForeignProcess }
}

// 只有确认不是受管实例（PID 被复用、参数不符）时才清除身份和身份文件。
func TestConfirmedForeignProcessClearsIdentity(t *testing.T) {
	pm := newHelperManager(t)
	id := processIdentity{PID: os.Getpid(), Created: 42, Executable: pm.singboxPath, Config: pm.configPath, Directory: pm.dataDir}
	pm.identity = id
	if err := pm.saveIdentity(id); err != nil {
		t.Fatal(err)
	}
	pm.inspect = func(int) (processIdentity, error) {
		return processIdentity{}, fmt.Errorf("进程参数不属于此管理器: %w", errForeignProcess)
	}
	if pm.IsRunning() || pm.GetPID() != 0 {
		t.Fatal("PID 被复用的进程被当成受管实例")
	}
	if pm.currentIdentity().PID != 0 {
		t.Fatal("确认不是受管实例后仍保留身份")
	}
	if _, err := os.Stat(pm.pidFile); !os.IsNotExist(err) {
		t.Fatalf("确认失联后没有删除身份文件: %v", err)
	}
}

// 状态查询每次都核实要 fork lsof/ps，短时间内的“确认存活”结果应复用。
func TestStatusReusesRecentlyVerifiedIdentity(t *testing.T) {
	pm := newHelperManager(t)
	id := processIdentity{PID: os.Getpid(), Created: 42, Executable: pm.singboxPath, Config: pm.configPath, Directory: pm.dataDir}
	pm.identity = id
	calls := 0
	pm.inspect = func(int) (processIdentity, error) { calls++; return id, nil }
	if !pm.IsRunning() || pm.GetPID() != id.PID || !pm.IsRunning() {
		t.Fatal("刚核实过的实例被判定为未运行")
	}
	if calls != 1 {
		t.Fatalf("短时间内重复核实了 %d 次进程身份", calls)
	}
	pm.clearIdentity(id)
}

// 转发器在就绪前失败时必须把原因写回就绪管道，否则父进程只能看到一个 EOF。
func TestLogRelayReportsStartupFailureReason(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := fileutil.PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(exe, "--internal-log-relay", dir, filepath.Join(dir, "missing.json")).Output()
	if err == nil {
		t.Fatal("缺少配置时转发器却报告成功")
	}
	if len(out) == 0 || out[0] != 0 {
		t.Fatalf("失败原因没有写回就绪管道: %q", out)
	}
	if !strings.Contains(string(out[1:]), "missing.json") {
		t.Fatalf("失败原因不明确: %q", out)
	}
}

// 父进程要把转发器的失败原因报出来，而不是笼统的 EOF。
func TestStartLogRelaySurfacesFailureReason(t *testing.T) {
	pm := newHelperManager(t)
	if err := os.Remove(pm.configPath); err != nil {
		t.Fatal(err)
	}
	_, err := pm.startLogRelay()
	if err == nil {
		t.Fatal("配置缺失时日志转发器却启动成功")
	}
	if !strings.Contains(err.Error(), "missing") && !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("父进程没有拿到转发器的失败原因: %v", err)
	}
	if strings.Contains(err.Error(), ": EOF") {
		t.Fatalf("失败原因退化成 EOF: %v", err)
	}
}

// 旧转发器退出需要几秒时（旧内核仍在收尾），新转发器要等得到锁而不是 2 秒就失败。
func TestLogRelayWaitsForSlowPreviousRelay(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := fileutil.PrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	lock, err := openLockFile(filepath.Join(dir, "singbox-relay.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := tryLock(lock); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "--internal-log-relay", dir, configPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	// 超过旧的 2 秒等待：只有等锁放宽后转发器才能接手。
	time.Sleep(2500 * time.Millisecond)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(stdout, b[:])
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil || b[0] != 1 {
			t.Fatalf("等待旧转发器释放锁后仍未就绪: %v %q", err, b)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("转发器没有在锁释放后就绪")
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("转发器退出异常: %v", err)
	}
}

func TestStartupFailureReportsRedactedFatalReason(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	err := pm.ApplyConfig([]byte(`{"crash":true,"fatal":"initial rule-set: geosite-netflix: unexpected status: 404","password":"hunter2-secret"}`))
	if err == nil || !strings.Contains(err.Error(), "FATAL[0000] initial rule-set: geosite-netflix: unexpected status: 404") {
		t.Fatalf("kernel reason missing: %v", err)
	}
	if strings.Contains(err.Error(), "hunter2-secret") || strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("unsafe kernel reason: %v", err)
	}
	if !pm.IsRunning() {
		t.Fatal("old process not restored")
	}
	// 后一次失败没有 FATAL 时，不能带出上一次的原因。
	err = pm.ApplyConfig([]byte(`{"crash":true}`))
	if err == nil || strings.Contains(err.Error(), "FATAL") {
		t.Fatalf("stale kernel reason: %v", err)
	}
}
