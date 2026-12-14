//go:build linux || darwin

package daemon

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func spawnSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("无法启动测试进程: %v", err)
	}
	// 立即回收子进程：僵尸进程仍能被 kill(pid, 0) 探测到，会干扰存活判断。
	// 真实的 TUN 内核由授权助手启动，不是管理器的子进程，不存在这个差异。
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-reaped
	})
	return cmd
}

// 授权会话失效后必须还能按 PID 终止 TUN 内核（Linux 助手以请求用户身份运行内核）。
func TestTerminateTunCoreStopsProcess(t *testing.T) {
	cmd := spawnSleep(t)
	pid := cmd.Process.Pid
	if !processAlive(pid) {
		t.Fatal("刚启动的进程没有被判定为存活")
	}
	if err := terminateTunCore(pid); err != nil {
		t.Fatalf("终止 TUN 内核失败: %v", err)
	}
	if processAlive(pid) {
		t.Fatalf("进程 %d 仍在运行", pid)
	}
}

// PID 被复用后，残留的 TUN 内核身份不能继续生效：命令行不匹配就不认，
// 避免状态一直显示“开启”，也避免对无关进程发信号。
func TestTunCoreIdentityRejectsReusedPid(t *testing.T) {
	cmd := spawnSleep(t)
	pm := &ProcessManager{}
	id := processIdentity{PID: cmd.Process.Pid, Created: time.Now().UnixNano(), DesktopTun: true}
	pm.mu.Lock()
	pm.identity = id
	pm.mu.Unlock()

	if pm.matches(id) {
		t.Fatal("把命令行不匹配的进程当成了授权助手的 TUN 内核")
	}
	if running, orphan := pm.DesktopTunRunning(); running || orphan {
		t.Fatalf("复用 PID 后仍在报告 TUN 运行: running=%v orphan=%v", running, orphan)
	}
	if verifyTunCorePid(cmd.Process.Pid) {
		t.Fatal("普通进程通过了 TUN 内核校验")
	}
}

// 会话仍可用时不依赖命令行校验：助手报告同一个 PID 就认为内核在运行。
func TestTunCoreIdentityFollowsLiveSession(t *testing.T) {
	cmd := spawnSleep(t)
	pm := &ProcessManager{tunSession: &stubTunSession{corePID: cmd.Process.Pid}}
	id := processIdentity{PID: cmd.Process.Pid, Created: time.Now().UnixNano(), DesktopTun: true}
	pm.mu.Lock()
	pm.identity = id
	pm.mu.Unlock()

	if !pm.matches(id) {
		t.Fatal("会话报告相同 PID 时仍判定为未运行")
	}
	if running, orphan := pm.DesktopTunRunning(); !running || orphan {
		t.Fatalf("有会话时不应报告为遗留内核: running=%v orphan=%v", running, orphan)
	}
	// 会话返回错误时（助手短暂无响应）不能抹掉运行状态。
	pm.tunSession = &stubTunSession{err: errStubSession}
	if !pm.matches(id) {
		t.Fatal("会话抖动时把运行中的内核判定为未运行")
	}
}

var errStubSession = errors.New("stub session error")

type stubTunSession struct {
	corePID int
	err     error
}

func (s *stubTunSession) start([]byte, *os.File) (int, error) { return s.corePID, nil }
func (s *stubTunSession) pid() (int, error)                   { return s.corePID, s.err }
func (s *stubTunSession) stop() error                         { return nil }
func (s *stubTunSession) close()                              {}

// StoreConfig 只落盘：关闭 TUN 要先写配置再停进程，避免停止失败时回滚成带 tun 的配置。
func TestStoreConfigDoesNotTouchProcess(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake-sing-box")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "generated", "config.json")
	pm := newProcessManager(binary, configPath, dir, false)

	first := []byte(`{"inbounds":[{"type":"mixed"}]}`)
	if err := pm.StoreConfig(first); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(configPath); err != nil || string(raw) != string(first) {
		t.Fatalf("配置没有落盘: %v %s", err, raw)
	}
	second := []byte(`{"inbounds":[]}`)
	if err := pm.StoreConfig(second); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(configPath + ".previous"); err != nil || string(raw) != string(first) {
		t.Fatalf("没有保留上一版本: %v %s", err, raw)
	}
	if pm.IsRunning() {
		t.Fatal("落盘配置不应启动内核")
	}
}
