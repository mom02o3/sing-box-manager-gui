package builder

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestRealKernelDownloadsCustomRemoteRuleSets(t *testing.T) {
	binary := os.Getenv("SBM_TEST_SINGBOX")
	if binary == "" {
		t.Skip("set SBM_TEST_SINGBOX for loopback rule-set integration")
	}
	version, err := exec.Command(binary, "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	const source = `{"version":1,"rules":[{"domain":"fixture.invalid"}]}`
	sourcePath := filepath.Join(dir, "fixture.json")
	binaryPath := filepath.Join(dir, "fixture.srs")
	if err := os.WriteFile(sourcePath, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	compile := exec.Command(binary, "rule-set", "compile", "--output", binaryPath, sourcePath)
	if output, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("compile rule set: %v\n%s", err, output)
	}
	compiled, err := os.ReadFile(binaryPath)
	if err != nil {
		t.Fatal(err)
	}
	var sourceHits, binaryHits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fixture.json":
			sourceHits.Add(1)
			_, _ = w.Write([]byte(source))
		case "/mirror/https://fixture.invalid/fixture.srs":
			binaryHits.Add(1)
			_, _ = w.Write(compiled)
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()
	settings := storage.DefaultSettings()
	settings.ClashAPIPort = 0
	settings.GithubProxy = origin.URL + "/mirror/"
	sets := []storage.CustomRuleSet{
		{Tag: "source", Remote: &storage.RemoteRuleSet{URL: origin.URL + "/fixture.json", Format: storage.RuleSetFormatSource, IntervalMinutes: 1440}},
		{Tag: "binary", Remote: &storage.RemoteRuleSet{URL: "https://fixture.invalid/fixture.srs", Format: storage.RuleSetFormatBinary, IntervalMinutes: 1440, UseGitHubProxy: true}},
	}
	rules := []storage.Rule{
		{Name: "source", RuleType: "rule_set", Values: []string{"source"}, Outbound: "DIRECT", Enabled: true},
		{Name: "binary", RuleType: "rule_set", Values: []string{"binary"}, Outbound: "DIRECT", Enabled: true},
	}
	config, err := gwBuilder(settings, rules).WithSingBoxVersion(string(version)).WithCustomRuleSets(sets).Build()
	if err != nil {
		t.Fatal(err)
	}
	// 仅验证规则集 HTTP 下载与缓存，关闭对宿主网络的监听和接口探测。
	config.Inbounds = nil
	config.Route.AutoDetectInterface = false
	config.NTP = nil
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	start := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, "run", "-c", path)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if ctx.Err() != context.DeadlineExceeded || !strings.Contains(string(output), "sing-box started") {
			t.Fatalf("kernel did not load remote rule sets: %v\n%s", err, output)
		}
	}
	start()
	if sourceHits.Load() != 1 || binaryHits.Load() != 1 {
		t.Fatalf("unexpected requests: source=%d binary=%d", sourceHits.Load(), binaryHits.Load())
	}
	origin.Close()
	start()
}

// 显式提供隔离下载的内核；只运行 check，绝不启动 TUN 或修改宿主网络。
func TestRealKernelGeneratedConfigurations(t *testing.T) {
	binary := os.Getenv("SBM_TEST_SINGBOX")
	if binary == "" {
		t.Skip("set SBM_TEST_SINGBOX for real kernel validation")
	}
	version, e := exec.Command(binary, "version").Output()
	if e != nil {
		t.Fatal(e)
	}
	source, e := storage.ParseCustomRuleSetSource(json.RawMessage(`{"version":5,"rules":[{"domain_suffix":["ngrok-free.app","ngrok-agent.com","ngrok.com","ngrok.zendesk.com"]}]}`))
	if e != nil {
		t.Fatal(e)
	}
	customRuleSet := storage.CustomRuleSet{Tag: "custom-ngrok", Name: "ngrok", Source: source}
	for _, mode := range []string{"desktop", "linux-desktop", "gateway", "dns-bypass"} {
		t.Run(mode, func(t *testing.T) {
			s := storage.DefaultSettings()
			platform := "darwin"
			if mode == "linux-desktop" {
				platform = "linux"
			}
			if mode == "gateway" || mode == "dns-bypass" {
				s = gatewaySettings()
				platform = "linux"
				s.DeviceGroups = []storage.DeviceGroup{{ID: "strict", Policy: "strict"}, {ID: "bypass", Policy: "bypass"}}
				s.Devices = []storage.Device{{ID: "1", Name: "fixture", Enabled: true, Addresses: []string{"192.0.2.177"}, GroupID: "strict"}, {ID: "2", Name: "fixture-bypass", Enabled: true, Addresses: []string{"192.0.2.205"}, GroupID: "bypass"}}
			}
			if mode == "dns-bypass" {
				s = dnsBypassSettings()
				s.DeviceGroups = []storage.DeviceGroup{{ID: "direct", Policy: "direct"}}
				s.Devices = []storage.Device{{ID: "d", Enabled: true, GroupID: "direct", Addresses: []string{"192.0.2.205"}}}
			}
			s.AllowLAN = true
			s.Hosts = []storage.HostEntry{{ID: "h", Domain: "nas.lan", IPs: []string{"192.0.2.9"}, Enabled: true}}
			rules := []storage.Rule{
				{Name: "source-protocol-range", Enabled: true, RuleType: "port_range", Values: []string{"6881:60000"}, SourceCIDRs: []string{"192.0.2.205"}, Network: []string{"udp"}, Protocol: []string{"stun"}, Outbound: "DIRECT"},
				{Name: "ngrok", Enabled: true, RuleType: "rule_set", Values: []string{customRuleSet.Tag}, Outbound: "DIRECT"},
			}
			b := NewConfigBuilder(s, []storage.Node{{Tag: "test-proxy", Type: "socks", Server: "203.0.113.2", ServerPort: 1080}}, nil, rules, nil).
				WithPlatform(platform).WithSingBoxVersion(string(version)).WithCustomRuleSets([]storage.CustomRuleSet{customRuleSet})
			raw, e := b.BuildJSON()
			if e != nil {
				t.Fatal(e)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			if e = os.WriteFile(path, []byte(raw), 0600); e != nil {
				t.Fatal(e)
			}
			action := "check"
			if (mode == "gateway" || mode == "dns-bypass") && runtime.GOOS != "linux" {
				action = "format"
				t.Log("非 Linux 主机只验证家庭模式配置解析；TUN/TProxy 完整 check 与数据面需 Linux")
			}
			cmd := exec.Command(binary, action, "-c", path)
			cmd.Dir = dir
			if out, e := cmd.CombinedOutput(); e != nil {
				t.Fatalf("real kernel rejected %s: %v\n%s", mode, e, out)
			}
		})
	}
}
