//go:build !windows

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestKernelHasIndependentProcessGroup(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	pid := pm.GetPID()
	if group, err := syscall.Getpgid(pid); err != nil || group != pid {
		t.Fatal("kernel was not isolated from manager process group")
	}
}

// 身份文件丢失（旧版本失联时被删掉）但内核仍在跑时，桌面模式启动必须把它找回来并停掉，
// 否则新会话会以为内核未运行：状态错、启动第二个内核、旧实例永久失控。
func TestDesktopStartupStopsUntrackedCore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// 与进程核实一致：命令行里出现的必须是解析后的可执行文件路径（macOS 的 /var → /private/var）。
	exe = absolutePath(exe)
	configPath := filepath.Join(dir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"marker":"stray"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "run", "-c", configPath)
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan struct{})
	stopped := false
	go func() { _ = cmd.Wait(); close(reaped) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if !stopped {
			<-reaped
		}
	})
	probe := NewProcessManager(exe, configPath, dir)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if id, err := inspectProcess(cmd.Process.Pid); err == nil && probe.expected(id) && id.Created > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("测试内核未被核实为受管实例")
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = NewDesktopProcessManager(exe, configPath, dir)
	select {
	case <-reaped:
		stopped = true
	case <-time.After(5 * time.Second):
		t.Fatal("桌面启动时没有回收遗留的受管内核")
	}
}

// 内核被外部终止（崩溃、被 kill）时要把退出原因交给上层；状态随后报告未运行。
func TestUnexpectedCoreExitInvokesHandler(t *testing.T) {
	pm := newHelperManager(t)
	exits := make(chan string, 1)
	pm.SetCoreExitHandler(func(pid int, reason string) { exits <- reason })
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pm.GetPID(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case reason := <-exits:
		if !strings.Contains(reason, "killed") && !strings.Contains(reason, "signal") {
			t.Fatalf("意外退出原因不明确: %q", reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("内核被外部终止后没有触发意外退出回调")
	}
	if pm.IsRunning() {
		t.Fatal("意外退出后仍报告运行中")
	}
}

// 恢复接管的实例（CLI/服务模式）没有子进程 Wait，靠监视协程发现退出并上报，
// 这样意外退出同样能触发上层自动重启。
func TestRecoveredCoreExitInvokesHandler(t *testing.T) {
	pm := newHelperManager(t)
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	adopted := NewProcessManager(pm.singboxPath, pm.configPath, pm.dataDir)
	exits := make(chan string, 1)
	adopted.SetCoreExitHandler(func(int, string) { exits <- "unexpected" })
	if !adopted.IsRunning() {
		t.Fatal("上一实例没有被恢复接管")
	}
	if err := syscall.Kill(adopted.GetPID(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exits:
	case <-time.After(5 * time.Second):
		t.Fatal("恢复接管的实例退出后没有触发意外退出回调")
	}
}

// 管理器主动停止内核不能触发意外退出回调，否则自动重启会和用户的停止打架。
func TestIntentionalStopDoesNotReportUnexpectedExit(t *testing.T) {
	pm := newHelperManager(t)
	exits := make(chan string, 2)
	pm.SetCoreExitHandler(func(pid int, reason string) { exits <- reason })
	if err := pm.Start(); err != nil {
		t.Fatal(err)
	}
	if err := pm.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case reason := <-exits:
		t.Fatalf("主动停止被当成意外退出: %s", reason)
	case <-time.After(500 * time.Millisecond):
	}
}
