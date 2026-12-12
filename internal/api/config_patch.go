package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/builder"
	"github.com/xiaobei/singbox-manager/internal/configpatch"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

type renderedConfig struct {
	raw                 string
	changes             []configpatch.Change
	addedCustomRuleSets []string
}

func renderConfig(b *builder.ConfigBuilder, settings *storage.Settings, text string) (renderedConfig, error) {
	base, err := b.BuildJSON()
	if err != nil || text == "" {
		return renderedConfig{raw: base}, err
	}
	patch, err := configpatch.Parse(text)
	if err != nil {
		return renderedConfig{}, err
	}
	raw, changes, err := patch.ApplyWithChanges(base)
	result := renderedConfig{raw: raw, changes: changes}
	if err != nil || raw == base {
		return result, err
	}
	result.raw, result.addedCustomRuleSets, err = b.ResolvePatchedCustomRuleSets(raw)
	if err == nil {
		err = validatePatchedConfig(base, result.raw, settings)
	}
	return result, err
}

func (s *Server) buildPatchDraft(data *storage.AppData, preview bool) (string, []configpatch.Change, error) {
	if s.jailActive() {
		if err := jailPatchConflict(data.PatchState().Draft); err != nil {
			return "", nil, err
		}
	}
	rendered, err := renderConfig(s.dataBuilder(data, preview), data.Settings, data.PatchState().Draft)
	return rendered.raw, rendered.changes, err
}

func patchRevision(patch storage.ConfigPatch) string {
	raw, _ := json.Marshal(patch)
	return configHash(raw)
}

func patchDraftResponse(c *gin.Context, patch storage.ConfigPatch) {
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"data": gin.H{
		"draft": patch.Draft, "published": patch.Published != "",
		"pending": patch.Draft != patch.Published, "revision": patchRevision(patch),
	}})
}

func (s *Server) getConfigPatch(c *gin.Context) {
	patchDraftResponse(c, s.store.GetConfigPatch())
}

func (s *Server) saveConfigPatch(c *gin.Context) {
	var req struct {
		Patch    *string `json:"patch"`
		Revision string  `json:"revision"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 6*configpatch.MaxBytes+1024)
	decoder := json.NewDecoder(c.Request.Body)
	if decoder.Decode(&req) != nil || req.Patch == nil || decoder.Decode(new(any)) != io.EOF {
		c.JSON(400, gin.H{"error": "JSON Patch 请求格式无效"})
		return
	}
	previous := s.store.GetConfigPatch()
	if patchRevision(previous) != req.Revision {
		c.JSON(409, gin.H{"error": "补丁草案已变化，请重新拉取后再编辑"})
		return
	}
	parsed, err := configpatch.Parse(*req.Patch)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	draft := strings.TrimSpace(*req.Patch)
	if len(parsed.Changes) == 0 {
		draft = ""
	}
	// jail 启用时不允许补丁再写 jail 相关条目，保存阶段就拒绝。
	if s.jailActive() {
		if err := jailPatchConflict(draft); err != nil {
			c.JSON(400, gin.H{"error": err.Error()})
			return
		}
	}
	patch := previous
	patch.Draft = draft
	if patch != previous {
		if err := s.store.UpdateConfigPatch(patch); err != nil {
			c.JSON(500, gin.H{"error": "保存 JSON Patch 草案失败"})
			return
		}
	}
	patchDraftResponse(c, patch)
}

func patchCheckRevision(raw string, patch storage.ConfigPatch) string {
	return configHash([]byte(configHash([]byte(raw)) + patchRevision(patch)))
}

// publishConfigPatch 由配置应用入口在持有写入锁和内核操作锁时调用。
func (s *Server) publishConfigPatch(c *gin.Context) {
	var req struct {
		Revision string `json:"revision"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	if c.ShouldBindJSON(&req) != nil || req.Revision == "" {
		c.JSON(400, gin.H{"error": "请先校验候选配置"})
		return
	}
	data := s.store.Snapshot()
	old := data.PatchState()
	if data.Settings.DeploymentRole == "gateway" && old.Draft == old.Published {
		c.JSON(409, gin.H{"error": "网关配置请在「部署与设备」中应用"})
		return
	}
	raw, _, err := s.buildPatchDraft(data, false)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if req.Revision != patchCheckRevision(raw, old) {
		c.JSON(409, gin.H{"error": "候选配置或补丁草案已变化，请刷新预览并重新校验"})
		return
	}
	if err := s.requireGatewayState(data.Settings); err != nil {
		c.JSON(409, gin.H{"error": err.Error()})
		return
	}
	next := old
	next.Published = next.Draft
	if status, err := s.applyConfigPatch([]byte(raw), old, next); err != nil {
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	s.explicitApplyResponse(c, "配置已校验并原子应用")
}
