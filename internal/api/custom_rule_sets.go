package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/xiaobei/singbox-manager/internal/service"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

type customRuleSetSummary struct {
	Tag         string                 `json:"tag"`
	Name        string                 `json:"name"`
	Version     int                    `json:"version"`
	RuleCount   int                    `json:"rule_count"`
	MatchCounts map[string]int         `json:"match_counts"`
	References  []string               `json:"references"`
	Revision    string                 `json:"revision"`
	Remote      *storage.RemoteRuleSet `json:"remote,omitempty"`
}

const publishedPatchReference = "已发布 JSON Patch"

func (s *Server) customRuleSetPatchReferences(data *storage.AppData) map[string][]string {
	patch := data.PatchState()
	if len(data.CustomRuleSets) == 0 || (patch.Published == "" && patch.Draft == "") {
		return nil
	}
	references := map[string][]string{}
	b := s.dataBuilder(data, true)
	collect := func(text, label string) {
		if text == "" {
			return
		}
		result, err := renderConfig(b, data.Settings, text)
		if err == nil {
			for _, tag := range result.addedCustomRuleSets {
				references[tag] = append(references[tag], label)
			}
		}
	}
	collect(patch.Published, publishedPatchReference)
	if patch.Draft != patch.Published {
		collect(patch.Draft, "JSON Patch 草案")
	}
	return references
}

func customRuleSetSummaries(data *storage.AppData, patchReferences map[string][]string) []customRuleSetSummary {
	summaries := make([]customRuleSetSummary, 0, len(data.CustomRuleSets))
	if len(data.CustomRuleSets) == 0 {
		return summaries
	}
	references := data.Settings.ImportedPolicy.ExternalRuleSetReferences()
	for tag, from := range patchReferences {
		references[tag] = append(references[tag], from...)
	}
	for _, rule := range data.Rules {
		if rule.RuleType != storage.CustomRuleSetType || len(rule.Values) != 1 {
			continue
		}
		label := rule.Name
		if label == "" {
			label = rule.ID
		}
		if !rule.Enabled {
			label += "（已停用）"
		}
		tag := rule.Values[0]
		references[tag] = append(references[tag], label)
	}
	for _, set := range data.CustomRuleSets {
		summaries = append(summaries, customRuleSetSummary{
			Tag: set.Tag, Name: set.Name, Version: set.Source.Version, RuleCount: len(set.Source.Rules),
			MatchCounts: set.Source.MatchCounts(), References: append([]string{}, references[set.Tag]...),
			Revision: customRuleSetRevision(set), Remote: set.Remote,
		})
	}
	return summaries
}

func customRuleSetRevision(set storage.CustomRuleSet) string {
	if r := set.Remote; r != nil {
		// 未修改内容的自动刷新不使正在编辑的表单过期。
		set.Remote = &storage.RemoteRuleSet{URL: r.URL, IntervalMinutes: r.IntervalMinutes}
	}
	raw, _ := json.Marshal(set)
	return configHash(raw)
}

func (s *Server) listCustomRuleSets(c *gin.Context) {
	data := s.store.Snapshot()
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"data": customRuleSetSummaries(data, s.customRuleSetPatchReferences(data))})
}

func (s *Server) getCustomRuleSet(c *gin.Context) {
	data := s.store.Snapshot()
	for _, set := range data.CustomRuleSets {
		if set.Tag == c.Param("tag") {
			c.Header("Cache-Control", "no-store")
			c.JSON(200, gin.H{"data": set, "revision": customRuleSetRevision(set)})
			return
		}
	}
	c.JSON(404, gin.H{"error": "自定义规则集不存在，请刷新"})
}

func (s *Server) saveCustomRuleSet(c *gin.Context) {
	var req struct {
		Name     string          `json:"name"`
		Source   json.RawMessage `json:"source"`
		Revision string          `json:"revision"`
		Remote   *struct {
			URL             string `json:"url"`
			IntervalMinutes *int   `json:"interval_minutes"`
		} `json:"remote"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, storage.MaxCustomRuleSetBytes+8192)
	decoder := json.NewDecoder(c.Request.Body)
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF {
		c.JSON(400, gin.H{"error": "规则集请求格式无效，JSON 最大为 1 MiB"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		c.JSON(400, gin.H{"error": "请填写规则集名称（最多 100 字）"})
		return
	}
	data := s.store.Snapshot()
	tag := c.Param("tag")
	var old storage.CustomRuleSet
	index := -1
	if tag != "" {
		index = slices.IndexFunc(data.CustomRuleSets, func(item storage.CustomRuleSet) bool { return item.Tag == tag })
		if index < 0 {
			c.JSON(404, gin.H{"error": "自定义规则集不存在，请刷新"})
			return
		}
		old = data.CustomRuleSets[index]
		if req.Revision != customRuleSetRevision(old) {
			c.JSON(409, gin.H{"error": "规则集已在其他页面修改，请重新打开后再编辑"})
			return
		}
	}
	set := storage.CustomRuleSet{Name: name, Tag: tag}
	if req.Remote == nil {
		source, err := storage.ParseCustomRuleSetSource(req.Source)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		set.Source = source
	} else {
		sourceURL, err := service.RemoteRuleSetURL(req.Remote.URL)
		if err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
		interval := storage.DefaultRemoteRuleSetInterval
		if req.Remote.IntervalMinutes != nil {
			interval = *req.Remote.IntervalMinutes
		} else if old.Remote != nil {
			interval = old.Remote.IntervalMinutes
		}
		if interval < 0 || int64(interval) > math.MaxInt64/int64(time.Minute) {
			c.JSON(400, gin.H{"error": "更新间隔必须为非负整数分钟"})
			return
		}
		set.Remote = &storage.RemoteRuleSet{URL: sourceURL, IntervalMinutes: interval}
		if old.Remote != nil && old.Remote.URL == sourceURL {
			*set.Remote, set.Source = *old.Remote, old.Source
			set.Remote.IntervalMinutes = interval
		} else {
			source, err := service.FetchRemoteRuleSet(c.Request.Context(), sourceURL)
			if err != nil {
				c.JSON(422, gin.H{"error": err.Error()})
				return
			}
			now := time.Now().UTC()
			set.Remote.LastAttemptAt, set.Remote.LastSuccessAt = now, now
			set.Source = source
		}
	}
	patchReferences := s.customRuleSetPatchReferences(data)
	status := http.StatusOK
	apply := false
	if index < 0 {
		set.Tag = "custom-" + uuid.NewString()
		data.CustomRuleSets = append(data.CustomRuleSets, set)
		status = http.StatusCreated
	} else {
		if customRuleSetRevision(set) == req.Revision {
			c.JSON(status, gin.H{"data": customRuleSetSummaries(data, patchReferences), "application": "unchanged"})
			return
		}
		apply = !ruleSetRulesEqual(old.Source, set.Source) && customRuleSetInUse(data, tag, patchReferences)
		data.CustomRuleSets[index] = set
	}
	if apply && set.Remote != nil {
		if err := s.checkRemoteRuleSetCandidate(data); err != nil {
			c.JSON(422, gin.H{"error": err.Error()})
			return
		}
	}
	if err := s.store.Replace(data); err != nil {
		c.JSON(500, gin.H{"error": "保存自定义规则集失败"})
		return
	}
	application, warning := "saved", ""
	if apply {
		var applyErr error
		application, applyErr = s.applyCustomRuleSetChange()
		if applyErr != nil {
			if set.Remote != nil {
				data.CustomRuleSets[index] = old
				if err := s.store.Replace(data); err != nil {
					c.JSON(500, gin.H{"error": fmt.Sprintf("自动应用失败（%v），原规则集恢复失败：%v", applyErr, err)})
					return
				}
				c.JSON(500, gin.H{"error": "自动应用失败，已恢复原规则集：" + applyErr.Error()})
				return
			}
			warning = "规则集已保存，自动应用失败：" + applyErr.Error()
		}
	}
	response := gin.H{"data": customRuleSetSummaries(data, patchReferences), "application": application}
	if warning != "" {
		response["warning"] = warning
	}
	c.JSON(status, response)
}

func ruleSetRulesEqual(a, b storage.CustomRuleSetSource) bool {
	left, _ := json.Marshal(a.Rules)
	right, _ := json.Marshal(b.Rules)
	return bytes.Equal(left, right)
}

func customRuleSetInUse(data *storage.AppData, tag string, patchReferences map[string][]string) bool {
	return slices.Contains(patchReferences[tag], publishedPatchReference) ||
		len(data.Settings.ImportedPolicy.ExternalRuleSetReferences()[tag]) > 0 ||
		slices.ContainsFunc(data.Rules, func(rule storage.Rule) bool {
			return rule.Enabled && rule.RuleType == storage.CustomRuleSetType && slices.Contains(rule.Values, tag)
		})
}

func (s *Server) applyCustomRuleSetChange() (string, error) {
	settings := s.store.GetSettings()
	if !settings.AutoApply || settings.DeploymentRole == "gateway" && !settings.Gateway.Enabled {
		return "saved", nil
	}
	if err := s.autoApplyConfig(); err != nil {
		return "failed", err
	}
	if s.processManager.IsRunning() {
		return "applied", nil
	}
	return "saved", nil
}

func (s *Server) deleteCustomRuleSet(c *gin.Context) {
	data := s.store.Snapshot()
	tag := c.Param("tag")
	patchReferences := s.customRuleSetPatchReferences(data)
	for i, summary := range customRuleSetSummaries(data, patchReferences) {
		if summary.Tag != tag {
			continue
		}
		if c.Query("revision") != summary.Revision {
			c.JSON(409, gin.H{"error": "规则集已在其他页面修改，请刷新后再删除"})
			return
		}
		if len(summary.References) != 0 {
			c.JSON(409, gin.H{
				"error": fmt.Sprintf("规则集仍被 %s 引用，请先移除引用", strings.Join(summary.References, "、")),
			})
			return
		}
		data.CustomRuleSets = slices.Delete(data.CustomRuleSets, i, i+1)
		if err := s.store.Replace(data); err != nil {
			c.JSON(500, gin.H{"error": "删除自定义规则集失败"})
			return
		}
		c.JSON(200, gin.H{"data": customRuleSetSummaries(data, patchReferences)})
		return
	}
	c.JSON(404, gin.H{"error": "自定义规则集不存在，请刷新"})
}

func (s *Server) validateManagedRule(rule storage.Rule) error {
	if rule.RuleType != storage.CustomRuleSetType {
		return storage.ValidateRule(rule, s.store.GetSettings().DeploymentRole == "gateway")
	}
	data := s.store.Snapshot()
	if err := storage.ValidateRule(rule, data.Settings.DeploymentRole == "gateway"); err != nil {
		return err
	}
	return storage.ValidateCustomRuleSetReference(rule, data.CustomRuleSets, data.Settings.ImportedPolicy)
}
