package builder

import (
	"encoding/json"
	"fmt"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func (b *ConfigBuilder) addCustomRuleSets(route *RouteConfig) error {
	if len(b.customRuleSets) == 0 {
		return nil
	}
	used := map[string]bool{}
	for _, rule := range b.rules {
		if rule.Enabled && rule.RuleType == storage.CustomRuleSetType {
			used[rule.Values[0]] = true
		}
	}
	for tag := range b.settings.ImportedPolicy.ExternalRuleSetReferences() {
		used[tag] = true
	}
	for _, set := range b.customRuleSets {
		if !used[set.Tag] {
			continue
		}
		inline, err := b.inlineCustomRuleSet(set)
		if err != nil {
			return err
		}
		route.RuleSet = append(route.RuleSet, inline)
	}
	return nil
}

func (b *ConfigBuilder) inlineCustomRuleSet(set storage.CustomRuleSet) (RuleSet, error) {
	if b.profile.Known && (b.profile.Major < 1 || b.profile.Major == 1 && b.profile.Minor < 10) {
		return RuleSet{}, fmt.Errorf("自定义规则集需要 sing-box 1.10 或以上")
	}
	return RuleSet{Tag: set.Tag, Type: "inline", Rules: set.Source.Rules}, nil
}

// ResolvePatchedCustomRuleSets 补齐补丁后仍在引用、但候选配置尚未定义的自定义规则集。
// 按规则引用查找（含逻辑子规则），同时保留补丁自己提供的定义。
func (b *ConfigBuilder) ResolvePatchedCustomRuleSets(raw string) (string, []string, error) {
	if len(b.customRuleSets) == 0 {
		return raw, nil, nil
	}
	var matched struct {
		Route struct {
			Rules []map[string]any `json:"rules"`
			Sets  []struct {
				Tag any `json:"tag"`
			} `json:"rule_set"`
		} `json:"route"`
		DNS struct {
			Rules []map[string]any `json:"rules"`
		} `json:"dns"`
	}
	if err := json.Unmarshal([]byte(raw), &matched); err != nil {
		return raw, nil, fmt.Errorf("补丁后的规则集或规则格式无效：%w", err)
	}
	missing := map[string]bool{}
	for _, rules := range [][]map[string]any{matched.Route.Rules, matched.DNS.Rules} {
		for _, rule := range rules {
			for _, tag := range storage.RuleSetReferences(rule) {
				missing[tag] = true
			}
		}
	}
	for _, set := range matched.Route.Sets {
		for _, tag := range storage.RuleSetTags(set.Tag) {
			delete(missing, tag)
		}
	}
	var tags []string
	var added []RuleSet
	for _, set := range b.customRuleSets {
		if !missing[set.Tag] {
			continue
		}
		tags = append(tags, set.Tag)
		inline, err := b.inlineCustomRuleSet(set)
		if err != nil {
			return raw, tags, err
		}
		added = append(added, inline)
	}
	if len(added) == 0 {
		return raw, nil, nil
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return raw, tags, err
	}
	var route map[string]json.RawMessage
	if encoded := config["route"]; len(encoded) > 0 {
		if err := json.Unmarshal(encoded, &route); err != nil {
			return raw, tags, err
		}
	}
	if route == nil {
		route = map[string]json.RawMessage{}
	}
	var sets []json.RawMessage
	if encoded := route["rule_set"]; len(encoded) > 0 {
		if err := json.Unmarshal(encoded, &sets); err != nil {
			return raw, tags, err
		}
	}
	for _, set := range added {
		rawSet, err := json.Marshal(set)
		if err != nil {
			return raw, tags, err
		}
		sets = append(sets, rawSet)
	}
	encodedSets, err := json.Marshal(sets)
	if err != nil {
		return raw, tags, err
	}
	route["rule_set"] = encodedSets
	encodedRoute, err := json.Marshal(route)
	if err != nil {
		return raw, tags, err
	}
	config["route"] = encodedRoute
	out, err := json.MarshalIndent(config, "", "  ")
	return string(out), tags, err
}
