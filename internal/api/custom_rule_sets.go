package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

type customRuleSetSummary struct {
	Tag         string         `json:"tag"`
	Name        string         `json:"name"`
	Version     int            `json:"version"`
	RuleCount   int            `json:"rule_count"`
	MatchCounts map[string]int `json:"match_counts"`
	References  []string       `json:"references"`
	Revision    string         `json:"revision"`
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
			Revision: customRuleSetRevision(set),
		})
	}
	return summaries
}

func customRuleSetRevision(set storage.CustomRuleSet) string {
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
	source, err := storage.ParseCustomRuleSetSource(req.Source)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	data := s.store.Snapshot()
	patchReferences := s.customRuleSetPatchReferences(data)
	tag := c.Param("tag")
	set := storage.CustomRuleSet{Name: name, Tag: tag, Source: source}
	apply := false
	status := http.StatusOK
	if tag == "" {
		set.Tag = "custom-" + uuid.NewString()
		data.CustomRuleSets = append(data.CustomRuleSets, set)
		status = http.StatusCreated
	} else {
		index := slices.IndexFunc(data.CustomRuleSets, func(item storage.CustomRuleSet) bool { return item.Tag == tag })
		if index < 0 {
			c.JSON(404, gin.H{"error": "自定义规则集不存在，请刷新"})
			return
		}
		old := data.CustomRuleSets[index]
		if req.Revision != customRuleSetRevision(old) {
			c.JSON(409, gin.H{"error": "规则集已在其他页面修改，请重新打开后再编辑"})
			return
		}
		if customRuleSetRevision(set) == req.Revision {
			c.JSON(status, gin.H{"data": customRuleSetSummaries(data, patchReferences), "application": "unchanged"})
			return
		}
		oldSource, _ := json.Marshal(old.Source.Rules)
		newSource, _ := json.Marshal(set.Source.Rules)
		if !bytes.Equal(oldSource, newSource) {
			apply = slices.Contains(patchReferences[tag], publishedPatchReference) ||
				len(data.Settings.ImportedPolicy.ExternalRuleSetReferences()[tag]) > 0 ||
				slices.ContainsFunc(data.Rules, func(rule storage.Rule) bool {
					return rule.Enabled && rule.RuleType == storage.CustomRuleSetType && slices.Contains(rule.Values, tag)
				})
		}
		data.CustomRuleSets[index] = set
	}
	if err := s.store.Replace(data); err != nil {
		c.JSON(500, gin.H{"error": "保存自定义规则集失败"})
		return
	}
	response := gin.H{"data": customRuleSetSummaries(data, patchReferences), "application": "saved"}
	if apply {
		response["application"], response["warning"] = s.applyCustomRuleSetChange()
	}
	c.JSON(status, response)
}

func (s *Server) applyCustomRuleSetChange() (application, warning string) {
	settings := s.store.GetSettings()
	if !settings.AutoApply || settings.DeploymentRole == "gateway" && !settings.Gateway.Enabled {
		return "saved", ""
	}
	if err := s.autoApplyConfig(); err != nil {
		return "failed", "规则集已保存，自动应用失败：" + err.Error()
	}
	if s.processManager.IsRunning() {
		return "applied", ""
	}
	return "saved", ""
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
