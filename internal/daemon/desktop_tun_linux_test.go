//go:build linux

package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testTunDNSTestOwner = "tun-owner"

// rulePath 在临时目录里复现真实安装路径（文件名与序号决定 polkitd 的读取顺序）。
func rulePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "rules.d", filepath.Base(tunDNSRuleInstallPath))
}

// 规则按账号收窄：渲染后的内容只认这一个账号，且必须落在 polkitd 会加载的 .rules 上。
func TestTunDNSRuleRendersOwnerScope(t *testing.T) {
	if !strings.HasSuffix(tunDNSRuleInstallPath, ".rules") {
		t.Fatalf("rule path %s is not a .rules file polkitd loads", tunDNSRuleInstallPath)
	}
	if !strings.Contains(string(tunDNSRuleTemplate), tunDNSRuleOwnerMarker) {
		t.Fatal("template lost its owner placeholder; the installed rule would be unscoped")
	}
	rule := string(tunDNSRuleContent(testTunDNSTestOwner))
	if !strings.Contains(rule, `subject.user !== "`+testTunDNSTestOwner+`"`) {
		t.Fatalf("rendered rule does not scope subject.user: %s", rule)
	}
	if !strings.Contains(rule, "subject.local") {
		t.Fatal("rendered rule does not require a local session")
	}
	if strings.Contains(rule, tunDNSRuleOwnerMarker) {
		t.Fatal("rendered rule still carries the placeholder")
	}
	for _, id := range []string{
		"org.freedesktop.resolve1.set-dns-over-tls",
		"org.freedesktop.resolve1.set-domains",
		"org.freedesktop.resolve1.set-default-route",
		"org.freedesktop.resolve1.set-dns-servers",
		"org.freedesktop.resolve1.revert",
	} {
		if !strings.Contains(rule, id) {
			t.Fatalf("rule does not cover %s", id)
		}
	}
	// 只覆盖 resolved 的设置类动作：同一份规则不能顺带放行别的 systemd 动作。
	for _, foreign := range []string{
		"org.freedesktop.systemd1",
		"org.freedesktop.login1",
		"org.freedesktop.network1",
		"org.freedesktop.NetworkManager",
	} {
		if strings.Contains(rule, foreign) {
			t.Fatalf("rule reaches past resolved DNS settings: %q", foreign)
		}
	}
	// 唯一的 YES 必须在 switch 的 case 分支里，不能是无条件放行。
	if got := strings.Count(rule, "polkit.Result.YES"); got != 1 {
		t.Fatalf("rule returns %d results, want the single scoped one", got)
	}
	switchStart := strings.Index(rule, "switch (action.id)")
	if switchStart < 0 || strings.Index(rule, "polkit.Result.YES") < switchStart {
		t.Fatal("rule returns YES outside the action switch")
	}
}

// 拿不到账号时不渲染：宁可不装，也不写出一条对任意本地用户放行的规则。
func TestTunDNSRuleRequiresOwner(t *testing.T) {
	if tunDNSRuleContent("") != nil {
		t.Fatal("rule rendered without an owner")
	}
}

// 助手只在规则缺失时安装一次：已有内容的规则属于管理员，不能被覆盖。
func TestInstallTunDNSRuleWritesOnce(t *testing.T) {
	target := rulePath(t)
	content := tunDNSRuleContent(testTunDNSTestOwner)
	if err := installTunDNSRuleAt(content, target); err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installed, content) {
		t.Fatal("installed rule differs from the rendered one")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0644 {
		t.Fatalf("rule mode is %v, want 0644", info.Mode().Perm())
	}
	// 目录里只应留下最终文件，不残留 polkitd 也会读取的临时文件。
	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(target) {
		t.Fatalf("rule directory holds %d entries, want only the rule", len(entries))
	}
	managed := []byte("// managed by the administrator\n")
	if err := os.WriteFile(target, managed, 0644); err != nil {
		t.Fatal(err)
	}
	if err := installTunDNSRuleAt(content, target); err != nil {
		t.Fatal(err)
	}
	if kept, err := os.ReadFile(target); err != nil || !bytes.Equal(kept, managed) {
		t.Fatalf("existing rule was replaced: %q (err %v)", kept, err)
	}
}

// 空内容不安装：polkitd 会读取该目录下的每个 .rules 文件。
func TestInstallTunDNSRuleIgnoresEmptyContent(t *testing.T) {
	target := rulePath(t)
	if err := installTunDNSRuleAt(nil, target); err != nil {
		t.Fatal(err)
	}
	if tunDNSRulePresentAt(target) {
		t.Fatal("empty rule content installed a rule")
	}
}
