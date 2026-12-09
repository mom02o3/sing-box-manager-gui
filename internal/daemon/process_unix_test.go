//go:build !windows

package daemon

import (
	"syscall"
	"testing"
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
