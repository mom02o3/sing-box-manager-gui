package builder

import (
	"encoding/json"
	"fmt"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func (b *ConfigBuilder) addCustomRuleSets(config *SingBoxConfig) error {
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
		definition, err := b.customRuleSetDefinition(set)
		if err != nil {
			return err
		}
		config.Route.RuleSet = append(config.Route.RuleSet, definition)
		if definition.Type == "remote" && config.Experimental == nil {
			config.Experimental = &ExperimentalConfig{CacheFile: &CacheFileConfig{Enabled: true}}
		}
	}
	return nil
}

func (b *ConfigBuilder) customRuleSetDefinition(set storage.CustomRuleSet) (RuleSet, error) {
	if remote := set.Remote; remote != nil {
		definition := RuleSet{
			Tag: set.Tag, Type: "remote", Format: remote.Format, URL: remote.URL,
			UpdateInterval: fmt.Sprintf("%dm", remote.IntervalMinutes),
		}
		if remote.UseGitHubProxy {
			definition.URL = b.buildRuleSetURL(remote.URL)
		}
		if b.profile.Known && (b.profile.Major > 1 || b.profile.Major == 1 && b.profile.Minor >= 14) {
			// 显式 HTTP 客户端自行直连拨号，经由引导解析器获取下载主机地址。
			definition.HTTPClient = &ruleSetHTTPClient{DomainResolver: "dns_direct"}
		} else {
			definition.DownloadDetour = "DIRECT"
		}
		return definition, nil
	}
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
	var addedRemote bool
	for _, set := range b.customRuleSets {
		if !missing[set.Tag] {
			continue
		}
		tags = append(tags, set.Tag)
		definition, err := b.customRuleSetDefinition(set)
		if err != nil {
			return raw, tags, err
		}
		added = append(added, definition)
		addedRemote = addedRemote || definition.Type == "remote"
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
	if addedRemote {
		experimental := map[string]json.RawMessage{}
		if encoded := config["experimental"]; len(encoded) > 0 {
			if err := json.Unmarshal(encoded, &experimental); err != nil {
				return raw, tags, err
			}
		}
		if experimental != nil && experimental["cache_file"] == nil {
			experimental["cache_file"] = json.RawMessage(`{"enabled":true}`)
			config["experimental"], err = json.Marshal(experimental)
			if err != nil {
				return raw, tags, err
			}
		}
	}
	out, err := json.MarshalIndent(config, "", "  ")
	return string(out), tags, err
}
