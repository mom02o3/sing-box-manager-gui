//go:build !linux

package daemon

import "os/exec"

// applyCorePdeathsig 在非 Linux 平台没有等价机制；macOS 只能靠正常退出时主动停，
// 以及下次启动时对账（见 plan 4.1）。
func (pm *ProcessManager) applyCorePdeathsig(*exec.Cmd) {}
