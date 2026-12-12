package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/xiaobei/singbox-manager/internal/configpatch"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

const (
	backupFormat   = "sbm-settings-backup"
	backupVersion  = 1
	backupMaxBytes = 16 << 20
)

type settingsBackup struct {
	Format   string                     `json:"format"`
	Version  int                        `json:"version"`
	Sections map[string]json.RawMessage `json:"sections"`
}

type backupSection struct {
	key, label string
	read       func(*storage.AppData) (json.RawMessage, int)
	write      func(*storage.AppData, json.RawMessage) error
}

// The backup format deliberately uses dedicated types for transferable settings.
type backupGeneral struct {
	LogLevel             string `json:"log_level"`
	FinalOutbound        string `json:"final_outbound"`
	RuleSetBaseURL       string `json:"ruleset_base_url"`
	SubscriptionInterval int    `json:"subscription_interval"`
	GithubProxy          string `json:"github_proxy"`
}

type backupDNS struct {
	ProxyDNS  string                 `json:"proxy_dns"`
	DirectDNS string                 `json:"direct_dns"`
	Hosts     []storage.HostEntry    `json:"hosts"`
	SplitDNS  []storage.SplitDNSRule `json:"split_dns"`
}

type backupSubscriptions struct {
	Subscriptions []storage.Subscription          `json:"subscriptions"`
	Exclusions    []storage.SubscriptionExclusion `json:"exclusions"`
}

// backupConfigPatch 按原样转移补丁草案与已发布版本，导入后仍需在审阅页应用。
type backupConfigPatch struct {
	Draft     string `json:"draft"`
	Published string `json:"published"`
}

var backupSections = []backupSection{
	backupList("rules", "自定义分流规则", func(d *storage.AppData) *[]storage.Rule { return &d.Rules },
		func(r storage.Rule) string { return r.ID }, nil),
	backupList("rule_groups", "预设规则组", func(d *storage.AppData) *[]storage.RuleGroup { return &d.RuleGroups },
		func(g storage.RuleGroup) string { return g.ID }, nil),
	backupList("custom_rule_sets", "自定义规则集", func(d *storage.AppData) *[]storage.CustomRuleSet { return &d.CustomRuleSets },
		func(s storage.CustomRuleSet) string { return s.Tag }, validateBackupRuleSet),
	backupData("subscriptions", "订阅与排除配置", func(d *storage.AppData) (backupSubscriptions, int) {
		return backupSubscriptions{d.Subscriptions, d.SubscriptionExclusions}, len(d.Subscriptions) + len(d.SubscriptionExclusions)
	}, func(d *storage.AppData, v backupSubscriptions) error {
		if err := validateBackupIDs(v.Subscriptions, func(s storage.Subscription) string { return s.ID }); err != nil {
			return err
		}
		if err := validateBackupIDs(v.Exclusions, func(e storage.SubscriptionExclusion) string { return e.ID }); err != nil {
			return err
		}
		d.Subscriptions, d.SubscriptionExclusions = v.Subscriptions, v.Exclusions
		for _, sub := range v.Subscriptions {
			if !backupHTTPURL(sub.URL) {
				return fmt.Errorf("订阅 %q 的地址必须是有效的 HTTP 或 HTTPS URL", sub.Name)
			}
			if sub.ExclusionID != "" && d.SubscriptionExclusion(sub.ExclusionID) == nil {
				return fmt.Errorf("订阅 %q 缺少对应的排除配置", sub.Name)
			}
			if err := validateAgentNodes(sub.Nodes); err != nil {
				return err
			}
		}
		return nil
	}),
	backupList("manual_nodes", "手动节点", func(d *storage.AppData) *[]storage.ManualNode { return &d.ManualNodes },
		func(n storage.ManualNode) string { return n.ID }, func(n storage.ManualNode) error { return validateAgentNode(n.Node) }),
	backupList("filters", "筛选组", func(d *storage.AppData) *[]storage.Filter { return &d.Filters },
		func(f storage.Filter) string { return f.ID }, func(f storage.Filter) error {
			if strings.TrimSpace(f.Name) == "" || f.Mode != "urltest" && f.Mode != "select" {
				return fmt.Errorf("筛选组需要名称，模式须为自动测速或手动选择")
			}
			return nil
		}),
	backupData("dns", "DNS 与 Hosts", func(d *storage.AppData) (backupDNS, int) {
		s := d.Settings
		return backupDNS{s.ProxyDNS, s.DirectDNS, s.Hosts, s.SplitDNS}, len(s.Hosts) + len(s.SplitDNS) + 2
	}, func(d *storage.AppData, v backupDNS) error {
		if err := validateBackupIDs(v.Hosts, func(h storage.HostEntry) string { return h.ID }); err != nil {
			return err
		}
		if err := validateBackupIDs(v.SplitDNS, func(r storage.SplitDNSRule) string { return r.ID }); err != nil {
			return err
		}
		d.Settings.ProxyDNS, d.Settings.DirectDNS = v.ProxyDNS, v.DirectDNS
		d.Settings.Hosts, d.Settings.SplitDNS = v.Hosts, v.SplitDNS
		return nil
	}),
	backupData("general", "通用设置", func(d *storage.AppData) (backupGeneral, int) {
		s := d.Settings
		return backupGeneral{s.LogLevel, s.FinalOutbound, s.RuleSetBaseURL, s.SubscriptionInterval, s.GithubProxy}, 5
	}, func(d *storage.AppData, v backupGeneral) error {
		if v.SubscriptionInterval < 0 || int64(v.SubscriptionInterval) > math.MaxInt64/int64(time.Minute) {
			return fmt.Errorf("订阅更新间隔无效")
		}
		if (v.RuleSetBaseURL != "" && !backupHTTPURL(v.RuleSetBaseURL)) || (v.GithubProxy != "" && !backupHTTPURL(v.GithubProxy)) {
			return fmt.Errorf("规则集地址和 GitHub 代理须为 HTTP 或 HTTPS URL")
		}
		s := d.Settings
		s.LogLevel, s.FinalOutbound, s.RuleSetBaseURL = v.LogLevel, v.FinalOutbound, v.RuleSetBaseURL
		s.SubscriptionInterval, s.GithubProxy = v.SubscriptionInterval, v.GithubProxy
		return nil
	}),
	backupData("config_patch", "高级配置补丁", func(d *storage.AppData) (backupConfigPatch, int) {
		patch := d.PatchState()
		return backupConfigPatch{patch.Draft, patch.Published}, 2
	}, func(d *storage.AppData, v backupConfigPatch) error {
		for _, text := range []string{v.Draft, v.Published} {
			if _, err := configpatch.Parse(text); err != nil {
				return err
			}
		}
		d.ConfigPatch = nil
		if v != (backupConfigPatch{}) {
			d.ConfigPatch = &storage.ConfigPatch{Draft: v.Draft, Published: v.Published}
		}
		return nil
	}),
}

func backupData[T any](key, label string, get func(*storage.AppData) (T, int), put func(*storage.AppData, T) error) backupSection {
	return backupSection{key, label, func(data *storage.AppData) (json.RawMessage, int) {
		value, count := get(data)
		raw, _ := json.Marshal(value) // The store already holds JSON-compatible values.
		return raw, count
	}, func(data *storage.AppData, raw json.RawMessage) error {
		var value T
		raw = bytes.TrimSpace(raw)
		if bytes.Equal(raw, []byte("null")) {
			return fmt.Errorf("内容不能为空")
		}
		if bytes.HasPrefix(raw, []byte("{")) {
			// All fields defined for a versioned section must be present, including false and zero values.
			var actual, required map[string]json.RawMessage
			zero, _ := json.Marshal(value)
			_ = json.Unmarshal(zero, &required)
			_ = json.Unmarshal(raw, &actual)
			for field, defaultValue := range required {
				if actual[field] == nil || (bytes.Equal(actual[field], []byte("null")) && !bytes.Equal(defaultValue, []byte("null"))) {
					return fmt.Errorf("缺少字段 %s", field)
				}
			}
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&value); err != nil {
			return fmt.Errorf("内容格式无效")
		}
		return put(data, value)
	}}
}

func backupList[T any](key, label string, field func(*storage.AppData) *[]T, id func(T) string, validate func(T) error) backupSection {
	return backupData(key, label, func(data *storage.AppData) ([]T, int) {
		items := *field(data)
		if items == nil {
			items = []T{}
		}
		return items, len(items)
	}, func(data *storage.AppData, items []T) error {
		if err := validateBackupIDs(items, id); err != nil {
			return err
		}
		if validate != nil {
			for _, item := range items {
				if err := validate(item); err != nil {
					return err
				}
			}
		}
		*field(data) = items
		return nil
	})
}

func validateBackupIDs[T any](items []T, id func(T) string) error {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		key := id(item)
		if strings.TrimSpace(key) == "" || seen[key] {
			return fmt.Errorf("存在空白或重复的标识 %q", key)
		}
		seen[key] = true
	}
	return nil
}

func backupHTTPURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != ""
}

func validateBackupRuleSet(set storage.CustomRuleSet) error {
	if set.Remote == nil {
		raw, _ := json.Marshal(set.Source)
		if _, err := storage.ParseCustomRuleSetSource(raw); err != nil {
			return fmt.Errorf("规则集 %q：%w", set.Name, err)
		}
		return nil
	}
	r := set.Remote
	if !backupHTTPURL(r.URL) || r.IntervalMinutes < 1 || int64(r.IntervalMinutes) > math.MaxInt64/int64(time.Minute) ||
		(r.Format != storage.RuleSetFormatSource && r.Format != storage.RuleSetFormatBinary) {
		return fmt.Errorf("规则集 %q 的远程地址、格式或更新间隔无效", set.Name)
	}
	return nil
}
