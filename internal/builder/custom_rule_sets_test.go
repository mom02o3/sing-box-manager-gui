package builder

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestCustomRuleSetInRouteAndDNS(t *testing.T) {
	source, err := storage.ParseCustomRuleSetSource(json.RawMessage(`{"version":5,"rules":[{"domain_suffix":["ngrok.com","ngrok-free.app"]},{"domain":"ngrok.zendesk.com"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	set := storage.CustomRuleSet{Tag: "custom-ngrok", Source: source}
	rules := []storage.Rule{
		{Name: "ngrok", RuleType: "rule_set", Values: []string{set.Tag}, SourceCIDRs: []string{"192.0.2.10/32"}, Outbound: "DIRECT", Enabled: true, Priority: 20},
		{Name: "ngrok HTTPS", RuleType: "rule_set", Values: []string{set.Tag}, Ports: []int{443}, Outbound: "REJECT", Enabled: true, Priority: 10},
	}
	for _, mode := range []string{"desktop", "gateway", "dns-bypass"} {
		t.Run(mode, func(t *testing.T) {
			settings := storage.DefaultSettings()
			if mode == "gateway" {
				settings = gatewaySettings()
			} else if mode == "dns-bypass" {
				settings = dnsBypassSettings()
			}
			b := gwBuilder(settings, rules).WithCustomRuleSets([]storage.CustomRuleSet{set, {Tag: "unused", Source: source}})
			config, err := b.Build()
			if err != nil {
				t.Fatal(err)
			}
			if len(config.Route.RuleSet) != 1 || config.Route.RuleSet[0].Tag != set.Tag || config.Route.RuleSet[0].Type != "inline" ||
				!reflect.DeepEqual(config.Route.RuleSet[0].Rules, source.Rules) {
				t.Fatal(config.Route.RuleSet)
			}
			var customRoutes []RouteRule
			for _, route := range config.Route.Rules {
				if slices.Contains(storage.RuleSetReferences(route), set.Tag) {
					customRoutes = append(customRoutes, route)
				}
			}
			if len(customRoutes) != 2 || customRoutes[0]["outbound"] != "REJECT" || customRoutes[1]["outbound"] != "DIRECT" {
				t.Fatal(customRoutes)
			}
			raw, err := json.Marshal(config.DNS)
			if err != nil {
				t.Fatal(err)
			}
			var dns struct{ Rules []map[string]any }
			if err := json.Unmarshal(raw, &dns); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, match := range dns.Rules {
				if !slices.Contains(storage.RuleSetReferences(match), set.Tag) {
					continue
				}
				count++
				if match["server"] != "dns_direct" || !reflect.DeepEqual(match["source_ip_cidr"], []any{"192.0.2.10/32"}) {
					t.Fatal(match)
				}
			}
			if count != 1 {
				t.Fatal("port-limited rules must not be projected into DNS", string(raw))
			}
		})
	}

	settings := storage.DefaultSettings()
	old := gwBuilder(settings, rules).WithCustomRuleSets([]storage.CustomRuleSet{set}).WithSingBoxVersion("1.9.7")
	if _, err := old.Build(); err == nil || !strings.Contains(err.Error(), "1.10") {
		t.Fatal("an old core must get a clear error", err)
	}
}

func TestPatchedRuleSetsResolveDNSAndPreserveExplicitDefinitions(t *testing.T) {
	source, err := storage.ParseCustomRuleSetSource(json.RawMessage(`{"version":5,"rules":[{"domain":"library.example"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	settings := storage.DefaultSettings()
	settings.ClashAPIPort = 0
	settings.GithubProxy = "https://mirror.example/"
	b := gwBuilder(settings, nil).WithSingBoxVersion("1.13.0").WithCustomRuleSets([]storage.CustomRuleSet{
		{Tag: "resolved", Source: source},
		{Tag: "explicit", Source: source},
		{Tag: "unused", Source: source},
		{Tag: "remote", Remote: &storage.RemoteRuleSet{Format: "source", URL: "https://mirror.example/https://example.com/rules.json", IntervalMinutes: 45, UseGitHubProxy: true}},
	})
	raw := `{"route":{"rule_set":[{"type":"inline","tag":"explicit","rules":[{"domain":"from-patch.example"}]}]},"dns":{"rules":[{"type":"logical","mode":"and","rules":[{"rule_set":["explicit","resolved","remote"]}],"action":"reject"}]}}`
	output, added, err := b.ResolvePatchedCustomRuleSets(raw)
	if err != nil || !slices.Equal(added, []string{"resolved", "remote"}) {
		t.Fatal(added, err)
	}
	for _, want := range []string{`"from-patch.example"`, `"library.example"`, `"resolved"`, `"type": "remote"`, `"download_detour": "DIRECT"`, `"update_interval": "45m"`, `"cache_file"`, `"url": "https://mirror.example/https://example.com/rules.json"`} {
		if !strings.Contains(output, want) {
			t.Fatal(want, output)
		}
	}
	if strings.Contains(output, `"unused"`) || strings.Contains(output, `"http_client"`) || strings.Count(output, `"tag": "explicit"`) != 1 {
		t.Fatal(output)
	}
}
