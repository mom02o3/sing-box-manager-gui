//go:build !windows

package daemon

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/xiaobei/singbox-manager/internal/kernel"
)

// 文案必须给出可执行的恢复命令，否则用户只会看到“身份验证失败”。
func TestCoreNotInspectableErrorNamesRecoveryCommand(t *testing.T) {
	message := coreNotInspectableError("/data/bin/sing-box").Error()
	for _, want := range []string{
		"setcap -r /data/bin/sing-box",
		"不建议 setcap",
		"TUN 虚拟网卡模式",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("提示缺少 %q: %s", want, message)
		}
	}
	// 路径为空时给出占位符，不能拼出 "setcap -r " 这种残缺命令。
	if message := coreNotInspectableError("").Error(); !strings.Contains(message, "setcap -r <数据目录>/bin/sing-box") {
		t.Fatalf("空路径的提示没有占位符: %s", message)
	}
}

// 只有“读不到 /proc/<pid>/{cwd,exe}”才归为带文件能力导致的不可检查，其它错误不能被误判。
func TestInspectUnreadableProcessClassifiesPermission(t *testing.T) {
	denied := &os.PathError{Op: "readlink", Path: "/proc/42/cwd", Err: syscall.EACCES}
	err := inspectUnreadableProcess(42, denied)
	if !errors.Is(err, errCoreNotInspectable) {
		t.Fatalf("权限不足没有被归类: %v", err)
	}
	if !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("归类后丢失原始原因: %v", err)
	}
	gone := &os.PathError{Op: "readlink", Path: "/proc/42/cwd", Err: syscall.ENOENT}
	if errors.Is(inspectUnreadableProcess(42, gone), errCoreNotInspectable) {
		t.Fatal("进程不存在被误判成带文件能力")
	}
	if !errors.Is(inspectUnreadableProcess(42, gone), fs.ErrNotExist) {
		t.Fatal("普通错误被改写")
	}
}

// 用系统里带文件能力的 ping 复现“不可 dump 的进程”，确认 inspectProcess 的归类与文案；
// 环境里没有带能力的 ping 时跳过。
func TestInspectProcessClassifiesUndumpableProcess(t *testing.T) {
	path, err := exec.LookPath("ping")
	if err != nil {
		t.Skip("没有可用的 ping")
	}
	if !kernel.HasFileCapability(path) {
		t.Skipf("%s 不带文件能力，构造不出不可 dump 的进程", path)
	}
	cmd := exec.Command(path, "-c", "5", "-i", "1", "-W", "1", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Skipf("无法启动 %s: %v", path, err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	// 等 exec 完成：只有 exec 之后进程才会变成不可 dump。
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := inspectProcess(cmd.Process.Pid)
		if err == nil {
			t.Fatalf("%s 的进程被当成可检查：本用例依赖它带文件能力", path)
		}
		if errors.Is(err, errCoreNotInspectable) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("不可 dump 的进程没有被归类: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if message := coreNotInspectableError(path).Error(); !strings.Contains(message, "setcap -r "+path) {
		t.Fatalf("提示没有给出该内核的恢复命令: %s", message)
	}
}
