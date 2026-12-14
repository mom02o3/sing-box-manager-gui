package main

import (
	"runtime"
	"strings"
	"testing"
)

// 跨屏缩放修复只注入 Linux（WebKitGTK 有此重绘缺陷）：脚本须监听设备像素比变化，
// 并用两帧 transform 强制整页重绘；其他平台不注入。
func TestScaleRepaintScript(t *testing.T) {
	script := scaleRepaintScript()
	if runtime.GOOS != "linux" {
		if script != "" {
			t.Fatalf("non-linux script: got %q, want empty", script)
		}
		return
	}
	for _, want := range []string{
		"matchMedia('(resolution: '",
		"devicePixelRatio",
		"translateZ(0)",
		"requestAnimationFrame",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("linux script missing %q:\n%s", want, script)
		}
	}
}
