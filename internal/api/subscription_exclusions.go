package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

type subscriptionExclusionRequest struct {
	storage.SubscriptionExclusion
	Revision string `json:"revision"`
}

type excludedSubscriptionNode struct {
	Tag     string `json:"tag"`
	Keyword string `json:"keyword"`
}

type subscriptionExclusionImpact struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	Enabled     bool                       `json:"enabled"`
	NodeCount   int                        `json:"node_count"`
	OldExcluded int                        `json:"old_excluded"`
	Excluded    []excludedSubscriptionNode `json:"excluded"`
}

func (s *Server) listSubscriptionExclusions(c *gin.Context) {
	c.JSON(200, gin.H{"data": s.store.GetSubscriptionExclusions()})
}

func subscriptionExclusionCandidate(before *storage.AppData, profile *storage.SubscriptionExclusion) (*storage.AppData, error) {
	profile.Name = strings.TrimSpace(profile.Name)
	keywords := make([]string, 0, len(profile.Keywords))
	seen := make(map[string]bool, len(profile.Keywords))
	for _, raw := range profile.Keywords {
		keyword := strings.TrimSpace(raw)
		key := strings.ToLower(keyword)
		if key != "" && !seen[key] {
			keywords = append(keywords, keyword)
			seen[key] = true
		}
	}
	profile.Keywords = keywords
	if profile.Name == "" || len(profile.Keywords) == 0 {
		return nil, fmt.Errorf("请输入配置名称和至少一个排除关键字")
	}
	if profile.ID != "" && before.SubscriptionExclusion(profile.ID) == nil {
		return nil, fmt.Errorf("排除配置已不存在，请刷新列表")
	}
	for _, existing := range before.SubscriptionExclusions {
		if existing.ID != profile.ID && strings.EqualFold(existing.Name, profile.Name) {
			return nil, fmt.Errorf("已存在同名的排除配置")
		}
	}
	candidate := *before
	candidate.SubscriptionExclusions = slices.Clone(before.SubscriptionExclusions)
	if profile.ID != "" {
		*candidate.SubscriptionExclusion(profile.ID) = *profile
	} else {
		candidate.SubscriptionExclusions = append(candidate.SubscriptionExclusions, *profile)
	}
	return &candidate, nil
}

func exclusionRevision(before *storage.AppData, profile storage.SubscriptionExclusion) string {
	value := struct {
		Data    *storage.AppData
		Profile storage.SubscriptionExclusion
	}{before, profile}
	raw, _ := json.Marshal(value)
	return configHash(raw)
}

func (s *Server) previewSubscriptionExclusion(c *gin.Context) {
	var req subscriptionExclusionRequest
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"error": "排除配置格式无效"})
		return
	}
	before := s.store.Snapshot()
	candidate, err := subscriptionExclusionCandidate(before, &req.SubscriptionExclusion)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	impacts := make([]subscriptionExclusionImpact, 0)
	if req.ID != "" {
		old := before.SubscriptionExclusion(req.ID)
		for _, sub := range candidate.Subscriptions {
			if sub.ExclusionID != req.ID {
				continue
			}
			impact := subscriptionExclusionImpact{
				ID: sub.ID, Name: sub.Name, Enabled: sub.Enabled, NodeCount: len(sub.Nodes),
				Excluded: []excludedSubscriptionNode{},
			}
			for _, node := range sub.Nodes {
				if old.Match(node.Tag) != "" {
					impact.OldExcluded++
				}
				if keyword := req.Match(node.Tag); keyword != "" {
					impact.Excluded = append(impact.Excluded, excludedSubscriptionNode{Tag: node.Tag, Keyword: keyword})
				}
			}
			impacts = append(impacts, impact)
		}
	}
	result := gin.H{"revision": exclusionRevision(before, req.SubscriptionExclusion), "subscriptions": impacts}
	if slices.ContainsFunc(impacts, func(impact subscriptionExclusionImpact) bool { return impact.Enabled }) {
		if err := s.validateSubscriptionExclusionChange(before, candidate); err != nil {
			result["validation_error"] = err.Error()
		}
	}
	c.JSON(200, gin.H{"data": result})
}

func (s *Server) saveSubscriptionExclusion(c *gin.Context) {
	var req subscriptionExclusionRequest
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"error": "排除配置格式无效"})
		return
	}
	req.ID = c.Param("id")
	before := s.store.Snapshot()
	candidate, err := subscriptionExclusionCandidate(before, &req.SubscriptionExclusion)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if req.Revision != exclusionRevision(before, req.SubscriptionExclusion) {
		c.JSON(409, gin.H{"error": "订阅或配置已变化，请重新预览后保存"})
		return
	}
	affectsConfig := req.ID != "" && slices.ContainsFunc(before.Subscriptions, func(sub storage.Subscription) bool {
		return sub.ExclusionID == req.ID && sub.Enabled
	})
	if req.ID == "" {
		req.ID = uuid.NewString()
		candidate.SubscriptionExclusions[len(candidate.SubscriptionExclusions)-1].ID = req.ID
	}
	if affectsConfig {
		if err := s.validateSubscriptionExclusionChange(before, candidate); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
	}
	s.persistSubscriptionExclusionChange(c, before, candidate, req.SubscriptionExclusion, affectsConfig)
}

func (s *Server) deleteSubscriptionExclusion(c *gin.Context) {
	data := s.store.Snapshot()
	id := c.Param("id")
	if data.SubscriptionExclusion(id) == nil {
		c.JSON(404, gin.H{"error": "排除配置不存在"})
		return
	}
	var names []string
	for _, sub := range data.Subscriptions {
		if sub.ExclusionID == id {
			names = append(names, sub.Name)
		}
	}
	if len(names) != 0 {
		c.JSON(409, gin.H{"error": "请先解除以下订阅的引用：" + strings.Join(names, "、")})
		return
	}
	data.SubscriptionExclusions = slices.DeleteFunc(data.SubscriptionExclusions, func(profile storage.SubscriptionExclusion) bool {
		return profile.ID == id
	})
	if err := s.store.Replace(data); err != nil {
		c.JSON(500, gin.H{"error": "删除排除配置失败"})
		return
	}
	c.JSON(200, gin.H{"message": "排除配置已删除"})
}

func (s *Server) validateSubscriptionExclusionChange(before, candidate *storage.AppData) error {
	type nodeRef struct{ subscription, tag string }
	retained := make(map[nodeRef]bool)
	for _, node := range candidate.EnabledNodes() {
		retained[nodeRef{node.SubscriptionID, node.Tag}] = true
	}
	var removed []storage.Node
	for _, node := range before.EnabledNodes() {
		if !retained[nodeRef{node.SubscriptionID, node.Tag}] {
			removed = append(removed, node)
		}
	}
	raw, err := buildPublishedConfig(s.dataBuilder(candidate, true).WithRemovedNodes(removed), candidate)
	if err == nil {
		if _, kernelErr := s.processManager.Version(); kernelErr == nil {
			err = s.processManager.CheckConfig([]byte(raw))
		}
	}
	if err != nil {
		return fmt.Errorf("筛选后的配置校验失败：%w", err)
	}
	return nil
}

func (s *Server) persistSubscriptionExclusionChange(c *gin.Context, before, candidate *storage.AppData, data any, affectsConfig bool) {
	if err := s.store.Replace(candidate); err != nil {
		c.JSON(500, gin.H{"error": "保存失败"})
		return
	}
	if affectsConfig {
		if err := s.autoApplyConfig(); err != nil {
			if restoreErr := s.store.Replace(before); restoreErr != nil {
				c.JSON(500, gin.H{"error": "应用失败且无法恢复先前设置：" + err.Error() + "；" + restoreErr.Error()})
				return
			}
			c.JSON(500, gin.H{"error": "应用失败，已恢复先前设置：" + err.Error()})
			return
		}
	}
	c.JSON(200, gin.H{"data": data})
}
