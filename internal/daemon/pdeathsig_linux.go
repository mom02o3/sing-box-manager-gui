//go:build linux

package daemon

import (
	"os/exec"
	"syscall"
)

// applyCorePdeathsig 让内核随 sbm 进程结束（4.1，仅桌面模式）。
// Linux 的 Pdeathsig 在创建子进程的那个线程退出时触发，Go 可能回收线程，存在误杀风险；
// 若观察到 sing-box 无故退出，改用持有者看门狗加启动对账替代。
func (pm *ProcessManager) applyCorePdeathsig(cmd *exec.Cmd) {
	if !pm.desktop {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}
