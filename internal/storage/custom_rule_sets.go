package storage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const MaxCustomRuleSetBytes = 1 << 20
const CustomRuleSetType = "rule_set"
const DefaultRemoteRuleSetInterval = 24 * 60

type CustomRuleSet struct {
	Tag    string              `json:"tag"`
	Name   string              `json:"name"`
	Source CustomRuleSetSource `json:"source"`
	Remote *RemoteRuleSet      `json:"remote,omitempty"`
}

type RemoteRuleSet struct {
	URL             string    `json:"url"`
	IntervalMinutes int       `json:"interval_minutes"`
	LastAttemptAt   time.Time `json:"last_attempt_at"`
	LastSuccessAt   time.Time `json:"last_success_at"`
	LastError       string    `json:"last_error,omitempty"`
}

type RemoteRuleSetTarget struct {
	Tag    string
	Remote RemoteRuleSet
}

func (s *JSONStore) DueRemoteRuleSets(now time.Time) []RemoteRuleSetTarget {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var due []RemoteRuleSetTarget
	for _, set := range s.data.CustomRuleSets {
		remote := set.Remote
		if remote != nil && remote.IntervalMinutes > 0 &&
			!remote.LastAttemptAt.Add(time.Duration(remote.IntervalMinutes)*time.Minute).After(now) {
			due = append(due, RemoteRuleSetTarget{Tag: set.Tag, Remote: *remote})
		}
	}
	return due
}

type CustomRuleSetSource struct {
	Version int                          `json:"version"`
	Rules   []map[string]json.RawMessage `json:"rules"`
}

func ParseCustomRuleSetSource(raw json.RawMessage) (CustomRuleSetSource, error) {
	var source CustomRuleSetSource
	if len(raw) > MaxCustomRuleSetBytes {
		return source, fmt.Errorf("规则集 JSON 超过 1 MiB")
	}
	if !json.Valid(raw) {
		return source, fmt.Errorf("请输入有效的规则集 JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&source); err != nil {
		return source, fmt.Errorf("规则集 JSON 格式有误：%w", err)
	}
	// 这些源文件版本的域名字段可以直接写入内联规则集。
	if source.Version < 1 || source.Version > 5 {
		return source, fmt.Errorf("version 必须是 1 到 5 的整数")
	}
	if len(source.Rules) == 0 {
		return source, fmt.Errorf("rules 至少需要一条域名规则")
	}
	for index, rule := range source.Rules {
		conditionCount := 0
		for field, rawValues := range rule {
			location := fmt.Sprintf("rules[%d].%s", index, field)
			switch field {
			case "type":
				var kind string
				if json.Unmarshal(rawValues, &kind) != nil || kind != "default" {
					return source, fmt.Errorf("%s 只支持 default", location)
				}
				continue
			case "domain", "domain_suffix", "domain_keyword", "domain_regex":
			default:
				return source, fmt.Errorf("%s 暂不支持", location)
			}
			values := domainRuleSetValues(rawValues)
			if len(values) == 0 {
				return source, fmt.Errorf("%s 需要非空字符串或字符串数组", location)
			}
			for i, value := range values {
				if strings.TrimSpace(value) == "" {
					return source, fmt.Errorf("%s[%d] 不能为空", location, i)
				}
				switch field {
				case "domain", "domain_suffix":
					domain := value
					if field == "domain_suffix" {
						domain = strings.TrimPrefix(domain, ".")
					}
					if !domainPattern.MatchString(domain) || strings.HasPrefix(domain, ".") ||
						strings.Contains(domain, "..") || strings.Contains(domain, "*") {
						return source, fmt.Errorf("%s[%d] 域名无效", location, i)
					}
				case "domain_regex":
					if _, err := regexp.Compile(value); err != nil {
						return source, fmt.Errorf("%s[%d] 正则表达式无效：%w", location, i, err)
					}
				}
			}
			conditionCount += len(values)
		}
		if conditionCount == 0 {
			return source, fmt.Errorf("rules[%d] 缺少域名条件", index)
		}
	}
	return source, nil
}

func (source CustomRuleSetSource) MatchCounts() map[string]int {
	counts := map[string]int{}
	for _, rule := range source.Rules {
		for field, raw := range rule {
			if field != "type" {
				counts[field] += len(domainRuleSetValues(raw))
			}
		}
	}
	return counts
}

func domainRuleSetValues(raw json.RawMessage) []string {
	var values []string
	if json.Unmarshal(raw, &values) == nil {
		return values
	}
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return []string{value}
	}
	return nil
}

func ValidateCustomRuleSetReference(rule Rule, sets []CustomRuleSet, imported *ImportedPolicy) error {
	if rule.RuleType != CustomRuleSetType {
		return nil
	}
	if len(rule.Values) != 1 {
		return fmt.Errorf("请选择一个自定义规则集")
	}
	tag := rule.Values[0]
	for _, set := range sets {
		if set.Tag != tag {
			continue
		}
		if imported.HasRuleSet(tag) {
			return fmt.Errorf("自定义规则集「%s」与导入配置的规则集标签冲突，请另存为新规则集", set.Name)
		}
		return nil
	}
	return fmt.Errorf("自定义规则集不存在：%s", tag)
}

// HasRuleSet 判断标签是否由导入配置自己定义。新版内核允许一个定义使用多个标签。
func (p *ImportedPolicy) HasRuleSet(tag string) bool {
	if p == nil {
		return false
	}
	for _, set := range p.RuleSets {
		if slices.Contains(RuleSetTags(set["tag"]), tag) {
			return true
		}
	}
	return false
}

// RuleSetTags 读取 sing-box 接受的单值或列表。
func RuleSetTags(value any) []string {
	switch tags := value.(type) {
	case string:
		return []string{tags}
	case []string:
		return tags
	case []any:
		var result []string
		for _, entry := range tags {
			if tag, ok := entry.(string); ok {
				result = append(result, tag)
			}
		}
		return result
	}
	return nil
}

// RuleSetReferences 查找普通及逻辑规则中的规则集引用。
func RuleSetReferences(rule map[string]any) []string {
	var tags []string
	tags = append(tags, RuleSetTags(rule["rule_set"])...)
	if children, ok := rule["rules"].([]any); ok {
		for _, child := range children {
			if nested, ok := child.(map[string]any); ok {
				tags = append(tags, RuleSetReferences(nested)...)
			}
		}
	}
	return tags
}

func (p *ImportedPolicy) ExternalRuleSetReferences() map[string][]string {
	references := map[string][]string{}
	if p == nil {
		return references
	}
	defined := map[string]bool{}
	for _, set := range p.RuleSets {
		for _, tag := range RuleSetTags(set["tag"]) {
			defined[tag] = true
		}
	}
	add := func(rule map[string]any, label string) {
		for _, tag := range RuleSetReferences(rule) {
			if !defined[tag] && !slices.Contains(references[tag], label) {
				references[tag] = append(references[tag], label)
			}
		}
	}
	for i, rule := range p.Rules {
		add(rule, fmt.Sprintf("导入分流规则第 %d 条", i+1))
	}
	if rules, ok := p.DNS["rules"].([]any); ok {
		for i, entry := range rules {
			if rule, ok := entry.(map[string]any); ok {
				add(rule, fmt.Sprintf("导入 DNS 规则第 %d 条", i+1))
			}
		}
	}
	return references
}
