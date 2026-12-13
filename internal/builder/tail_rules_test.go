package builder

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestTailRulesAfterPresetsAndImportedRules(t *testing.T) {
	for _, imported := range []bool{false, true} {
		s := storage.DefaultSettings()
		s.TunEnabled = false
		want := []string{"early.example", "late-priority.example", "geosite-geolocation-cn"}
		final := "Final"
		if imported {
			s.ImportedPolicy = &storage.ImportedPolicy{Final: "DIRECT", Rules: []map[string]any{
				{"domain": []string{"imported-first.example"}, "outbound": "DIRECT"},
				{"domain": []string{"imported-second.example"}, "outbound": "DIRECT"},
			}}
			want = append(want, "imported-first.example", "imported-second.example")
			final = "DIRECT"
		}
		rules := []storage.Rule{
			{Placement: storage.RulePlacementTail, Priority: 999, Enabled: true, RuleType: "domain", Values: []string{"tail-first.example"}, Outbound: "DIRECT"},
			{Priority: 100, Enabled: true, RuleType: "domain", Values: []string{"late-priority.example"}, Outbound: "DIRECT"},
			{Placement: storage.RulePlacementTail, Enabled: false, RuleType: "domain", Values: []string{"disabled.example"}, Outbound: "DIRECT"},
			{Priority: 1, Enabled: true, RuleType: "domain", Values: []string{"early.example"}, Outbound: "DIRECT"},
			{Placement: storage.RulePlacementTail, Priority: -999, Enabled: true, RuleType: "domain", Values: []string{"tail-second.example"}, Outbound: "DIRECT"},
		}
		b := gwBuilder(s, rules)
		b.ruleGroups = []storage.RuleGroup{{Name: "中国地区", Enabled: true, SiteRules: []string{"geolocation-cn"}, Outbound: "DIRECT"}}
		c, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, "tail-first.example", "tail-second.example")
		var got []string
		for _, r := range c.Route.Rules[len(c.Route.Rules)-len(want):] {
			got = append(got, stringsFrom(r["domain"])...)
			got = append(got, stringsFrom(r["rule_set"])...)
		}
		if !reflect.DeepEqual(got, want) || c.Route.Final != final {
			t.Fatalf("imported=%t: got %v, final=%s; want %v, final=%s", imported, got, c.Route.Final, want, final)
		}
		dns, _ := json.Marshal(c.DNS)
		if strings.Contains(string(dns), "tail-first.example") || strings.Contains(string(dns), "tail-second.example") {
			t.Fatalf("ordinary DNS must not let tail route rules override its own order: %s", dns)
		}
	}
}

func TestTailRulesDNSBypassRouteProjection(t *testing.T) {
	s := dnsBypassSettings()
	s.ImportedPolicy = &storage.ImportedPolicy{
		Final: "DIRECT",
		Rules: []map[string]any{{"domain_suffix": []string{"imported.example"}, "outbound": "DIRECT"}},
		DNS: map[string]any{
			"servers": []any{map[string]any{"type": "udp", "tag": "lan-resolver", "server": "192.0.2.1"}},
			"rules":   []any{map[string]any{"server": "lan-resolver"}},
		},
	}
	rules := []storage.Rule{
		{Placement: storage.RulePlacementTail, Enabled: true, RuleType: "domain_suffix", Values: []string{"tail.example"}, Outbound: "DIRECT"},
		{Placement: storage.RulePlacementTail, Enabled: true, RuleType: "domain_suffix", Values: []string{"port-only.example"}, Ports: []int{443}, Outbound: "DIRECT"},
		{Placement: storage.RulePlacementTail, Enabled: true, RuleType: "ip_cidr", Values: []string{"198.51.100.1/32"}, Outbound: "DIRECT"},
	}
	c, err := gwBuilder(s, rules).Build()
	if err != nil {
		t.Fatal(err)
	}
	route := c.Route.Rules
	if len(route) < 4 || !reflect.DeepEqual(route[len(route)-2]["port"], []int{443}) || route[len(route)-1]["ip_cidr"] == nil {
		t.Fatalf("tail traffic conditions missing: %v", route)
	}
	dns := c.DNS.Raw["rules"].([]any)
	var matches []string
	for _, item := range dns {
		rule := item.(map[string]any)
		for _, domain := range stringsFrom(rule["domain_suffix"]) {
			matches = append(matches, domain+":"+rule["server"].(string))
		}
		if rule["ip_cidr"] != nil || rule["port"] != nil {
			t.Fatalf("traffic condition leaked to DNS: %v", rule)
		}
	}
	want := []string{"imported.example:lan-resolver", "imported.example:dns_direct", "tail.example:dns_direct"}
	if !reflect.DeepEqual(matches, want) {
		t.Fatalf("DNS order or resolver changed: got %v, want %v", matches, want)
	}
}
