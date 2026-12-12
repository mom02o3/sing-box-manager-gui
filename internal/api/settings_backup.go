package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

const backupAPI = "/settings/backup"

type backupChange struct {
	Section string   `json:"section"`
	Before  int      `json:"before"`
	After   int      `json:"after"`
	Changed bool     `json:"changed"`
	Fields  []string `json:"fields,omitempty"`
}

type backupPreview struct {
	Revision string         `json:"revision"`
	Changes  []backupChange `json:"changes"`
	Blocker  string         `json:"blocker,omitempty"`
}

func (s *Server) setupSettingsBackupRoutes(api *gin.RouterGroup) {
	api.GET(backupAPI+"/export", s.exportSettingsBackup)
	api.POST(backupAPI+"/preview", s.previewSettingsBackup)
	api.POST(backupAPI+"/import", s.importSettingsBackup)
	api.GET(backupAPI+"/recovery", s.previewSettingsBackupRecovery)
	api.POST(backupAPI+"/recovery", s.restoreSettingsBackup)
}

func (s *Server) explicitApplyResponse(c *gin.Context, message string) {
	result := gin.H{"message": message}
	if err := s.store.FinishBackupApply(); err != nil {
		result["warning"] = "配置已应用，但保存备份应用状态失败，自动应用仍暂停"
	}
	c.JSON(200, result)
}

func selectBackupSections(keys []string) ([]backupSection, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("请至少选择一个备份部分")
	}
	requested := make(map[string]bool, len(keys))
	for _, key := range keys {
		requested[key] = true
	}
	var sections []backupSection
	for _, section := range backupSections {
		if requested[section.key] {
			sections = append(sections, section)
		}
	}
	if len(sections) != len(keys) {
		return nil, fmt.Errorf("备份部分无效或重复")
	}
	return sections, nil
}

func newSettingsBackup(data *storage.AppData, sections []backupSection) settingsBackup {
	backup := settingsBackup{backupFormat, backupVersion, make(map[string]json.RawMessage, len(sections))}
	for _, section := range sections {
		backup.Sections[section.key], _ = section.read(data)
	}
	return backup
}

func (s *Server) exportSettingsBackup(c *gin.Context) {
	sections, err := selectBackupSections(strings.Split(c.Query("sections"), ","))
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	raw, err := json.Marshal(newSettingsBackup(s.store.Snapshot(), sections))
	if err != nil {
		c.JSON(500, gin.H{"error": "生成 SBM 备份失败"})
		return
	}
	if len(raw) > backupMaxBytes {
		c.JSON(413, gin.H{"error": "备份超过 16 MiB，请分批选择要导出的内容"})
		return
	}
	c.Header("Content-Disposition", `attachment; filename="sbm-backup-`+time.Now().Format("2006-01-02")+`.json"`)
	c.Data(200, "application/json; charset=utf-8", raw)
}

func parseSettingsBackup(raw []byte) (settingsBackup, error) {
	var backup settingsBackup
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&backup) != nil || decoder.Decode(new(any)) != io.EOF || backup.Format != backupFormat {
		return settingsBackup{}, fmt.Errorf("请选择 SBM 导出的备份 JSON 文件")
	}
	if backup.Version != backupVersion {
		return settingsBackup{}, fmt.Errorf("SBM 备份版本 %d 暂不支持", backup.Version)
	}
	if len(backup.Sections) == 0 {
		return settingsBackup{}, fmt.Errorf("备份文件没有可导入的部分")
	}
	return backup, nil
}

func readSettingsBackupRequest(c *gin.Context) ([]byte, []backupSection, bool) {
	sections, err := selectBackupSections(strings.Split(c.Query("sections"), ","))
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return nil, nil, false
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(413, gin.H{"error": "备份文件超过 16 MiB"})
		} else {
			c.JSON(400, gin.H{"error": "无法读取备份文件"})
		}
		return nil, nil, false
	}
	return raw, sections, true
}

func prepareSettingsBackup(base *storage.AppData, raw []byte, sections []backupSection) (*storage.AppData, settingsBackup, backupPreview, error) {
	backup, err := parseSettingsBackup(raw)
	if err != nil {
		return nil, settingsBackup{}, backupPreview{}, err
	}
	baseRaw, err := json.Marshal(base)
	if err != nil {
		return nil, settingsBackup{}, backupPreview{}, err
	}
	settings := *base.Settings
	next := *base
	next.Settings = &settings
	recovery := settingsBackup{backupFormat, backupVersion, make(map[string]json.RawMessage, len(sections))}
	report := backupPreview{}
	keys := make([]string, 0, len(sections))
	for _, section := range sections {
		incoming, ok := backup.Sections[section.key]
		if !ok {
			return nil, settingsBackup{}, backupPreview{}, fmt.Errorf("备份文件中没有%s", section.label)
		}
		previous, before := section.read(base)
		if err := section.write(&next, incoming); err != nil {
			return nil, settingsBackup{}, backupPreview{}, fmt.Errorf("%s：%w", section.label, err)
		}
		updated, after := section.read(&next)
		changed := !bytes.Equal(previous, updated)
		if changed {
			recovery.Sections[section.key] = previous
		}
		change := backupChange{Section: section.key, Before: before, After: after, Changed: changed}
		if changed && (section.key == "general" || section.key == "dns" || section.key == "config_patch") {
			var oldFields, newFields map[string]json.RawMessage
			_ = json.Unmarshal(previous, &oldFields)
			_ = json.Unmarshal(updated, &newFields)
			for _, field := range slices.Sorted(maps.Keys(newFields)) {
				if !bytes.Equal(oldFields[field], newFields[field]) {
					change.Fields = append(change.Fields, field)
				}
			}
		}
		report.Changes = append(report.Changes, change)
		keys = append(keys, section.key)
	}
	report.Revision = configHash([]byte(configHash(baseRaw) + configHash(raw) + strings.Join(keys, ",")))
	return &next, recovery, report, nil
}

func (s *Server) checkSettingsBackup(base, next *storage.AppData, checkKernel bool) error {
	if err := validateBackupFilterReferences(base, next); err != nil {
		return err
	}
	// Keep the node-deletion reference checks and include the target's published patch.
	// The builder may normalize fields in node outbounds, so use a disposable copy.
	data := deepCopy(next)
	var removedSets []storage.CustomRuleSet
	for _, set := range base.CustomRuleSets {
		if !slices.ContainsFunc(next.CustomRuleSets, func(current storage.CustomRuleSet) bool { return current.Tag == set.Tag }) {
			removedSets = append(removedSets, set)
		}
	}
	if len(removedSets) > 0 {
		// Inspect the target's surviving rules and patches while the removed definitions can still be resolved.
		withRemoved := *data
		withRemoved.CustomRuleSets = append(slices.Clone(data.CustomRuleSets), removedSets...)
		patchRefs := s.customRuleSetPatchReferences(&withRemoved)
		importedRefs := data.Settings.ImportedPolicy.ExternalRuleSetReferences()
		for _, set := range removedSets {
			if len(patchRefs[set.Tag]) > 0 || len(importedRefs[set.Tag]) > 0 {
				return fmt.Errorf("自定义规则集 %q 仍被本机策略或 JSON Patch 引用", set.Name)
			}
		}
	}
	remaining := map[string]bool{}
	for _, node := range next.EnabledNodes() {
		remaining[node.Tag] = true
	}
	var removed []storage.Node
	for _, node := range base.EnabledNodes() {
		if !remaining[node.Tag] {
			removed = append(removed, node)
		}
	}
	// 导入的补丁必须能在本机候选配置上生效，否则审阅页无法校验和应用。
	patch := data.PatchState()
	patchImported := patch != base.PatchState()
	if patchImported && s.jailActive() {
		if err := jailPatchConflict(patch.Published); err != nil {
			return fmt.Errorf("补丁与本机 jail 设置冲突：%w", err)
		}
		if err := jailPatchConflict(patch.Draft); err != nil {
			return fmt.Errorf("补丁与本机 jail 设置冲突：%w", err)
		}
	}
	candidates := make([]string, 0, 2)
	published, err := buildPublishedConfig(s.dataBuilder(data, true).WithRemovedNodes(removed), data)
	if err != nil {
		if patchImported {
			return fmt.Errorf("已发布补丁无法应用到本机配置：%w", err)
		}
		return err
	}
	candidates = append(candidates, published)
	if patchImported && patch.Draft != patch.Published {
		draft, err := renderConfig(s.dataBuilder(data, true).WithRemovedNodes(removed), data.Settings, patch.Draft)
		if err != nil {
			return fmt.Errorf("补丁草案无法应用到本机配置：%w", err)
		}
		candidates = append(candidates, draft.raw)
	}
	// 未启用 jail 时内核拒绝启动引用 jail 的配置，导入前就应当说明。
	if patchImported && !s.jailActive() {
		for _, candidate := range candidates {
			if jailEntriesInConfig(candidate) {
				return fmt.Errorf("补丁写入了 jail 命名空间或 jail-tun 入站，但本机未启用 jail，导入后无法应用；请取消勾选「高级配置补丁」，或在补丁中移除这些条目并先在设置里启用 jail")
			}
		}
	}
	if checkKernel {
		if _, err := s.processManager.Version(); err == nil {
			for _, candidate := range candidates {
				if err := s.processManager.CheckConfig([]byte(candidate)); err != nil {
					return fmt.Errorf("sing-box 校验失败：%w", err)
				}
			}
		}
	}
	return nil
}

func validateBackupFilterReferences(base, next *storage.AppData) error {
	missing := func(data *storage.AppData) map[string]map[string]bool {
		subs, allNodes := map[string]bool{}, map[string]bool{}
		subNodes := map[string]map[string]bool{}
		for _, sub := range data.Subscriptions {
			set := make(map[string]bool, len(sub.Nodes))
			for _, n := range sub.Nodes {
				set[n.Tag], allNodes[n.Tag] = true, true
			}
			subs[sub.ID], subNodes[sub.ID] = true, set
		}
		for _, n := range data.ManualNodes {
			allNodes[n.Node.Tag] = true
		}
		result := make(map[string]map[string]bool, len(data.Filters))
		for _, f := range data.Filters {
			notFound := map[string]bool{}
			if !f.AllNodes {
				for _, id := range f.Subscriptions {
					if !subs[id] {
						notFound["订阅 "+id] = true
					}
				}
			}
			for _, tag := range f.NodeTags {
				found := allNodes[tag]
				if !f.AllNodes && len(f.Subscriptions) != 0 {
					found = false
					for _, id := range f.Subscriptions {
						found = found || subNodes[id][tag]
					}
				}
				if !found {
					notFound["节点 "+tag] = true
				}
			}
			result[f.ID] = notFound
		}
		return result
	}
	before, after := missing(base), missing(next)
	for _, f := range next.Filters {
		for _, dependency := range slices.Sorted(maps.Keys(after[f.ID])) {
			if !before[f.ID][dependency] {
				return fmt.Errorf("筛选组 %q 缺少%s，请一并导入依赖的数据", f.Name, dependency)
			}
		}
	}
	return nil
}

func (s *Server) previewSettingsBackup(c *gin.Context) {
	if raw, sections, ok := readSettingsBackupRequest(c); ok {
		s.previewBackupChanges(c, raw, sections)
	}
}

func (s *Server) previewBackupChanges(c *gin.Context, raw []byte, sections []backupSection) {
	base := s.store.Snapshot()
	next, recovery, report, err := prepareSettingsBackup(base, raw, sections)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if len(recovery.Sections) != 0 {
		if err := s.checkSettingsBackup(base, next, false); err != nil {
			report.Blocker = err.Error()
		}
	}
	c.JSON(200, gin.H{"data": report})
}

func (s *Server) importSettingsBackup(c *gin.Context) {
	if raw, sections, ok := readSettingsBackupRequest(c); ok {
		s.saveBackupChanges(c, raw, sections, false)
	}
}

func (s *Server) backupRecoveryPath(id string) string {
	return filepath.Join(s.store.GetDataDir(), "settings-backup-before-"+id+".json")
}

func (s *Server) readBackupRecovery(c *gin.Context) ([]byte, []backupSection, bool) {
	id := s.store.BackupRecoveryID()
	if id == "" {
		c.JSON(404, gin.H{"error": "没有可用的 SBM 导入恢复点"})
		return nil, nil, false
	}
	if err := uuid.Validate(id); err != nil {
		c.JSON(500, gin.H{"error": "SBM 导入恢复点标识无效"})
		return nil, nil, false
	}
	raw, err := os.ReadFile(s.backupRecoveryPath(id))
	recovery, invalid := parseSettingsBackup(raw)
	if err != nil || invalid != nil {
		c.JSON(500, gin.H{"error": "读取 SBM 导入恢复点失败"})
		return nil, nil, false
	}
	keys := make([]string, 0, len(recovery.Sections))
	for key := range recovery.Sections {
		keys = append(keys, key)
	}
	sections, err := selectBackupSections(keys)
	if err != nil {
		c.JSON(500, gin.H{"error": "SBM 导入恢复点格式无效"})
		return nil, nil, false
	}
	return raw, sections, true
}

func (s *Server) previewSettingsBackupRecovery(c *gin.Context) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if raw, sections, ok := s.readBackupRecovery(c); ok {
		s.previewBackupChanges(c, raw, sections)
	}
}

func (s *Server) restoreSettingsBackup(c *gin.Context) {
	if raw, sections, ok := s.readBackupRecovery(c); ok {
		s.saveBackupChanges(c, raw, sections, true)
	}
}

func (s *Server) saveBackupChanges(c *gin.Context, raw []byte, sections []backupSection, restoring bool) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	base := s.store.Snapshot()
	next, recovery, report, err := prepareSettingsBackup(base, raw, sections)
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if c.Query("revision") != report.Revision {
		c.JSON(409, gin.H{"error": "备份、选项或本机配置已变化，请重新预览"})
		return
	}
	if len(recovery.Sections) == 0 {
		c.JSON(200, gin.H{"message": "所选内容与本机一致"})
		return
	}
	if err := s.checkSettingsBackup(base, next, true); err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	if err := s.persistBackupChanges(next, recovery, restoring); err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	if base.Settings.SubscriptionInterval != next.Settings.SubscriptionInterval {
		s.scheduler.Restart()
	}
	message := "SBM 备份已导入为草案，请检查并应用"
	if restoring {
		message = "导入前的内容已恢复为草案，请检查并应用"
	}
	c.JSON(200, gin.H{"message": message})
}

func (s *Server) persistBackupChanges(next *storage.AppData, recovery settingsBackup, restoring bool) error {
	next.BackupPendingApply = true
	if restoring {
		if err := s.store.Replace(next); err != nil {
			return fmt.Errorf("保存恢复草案失败")
		}
		return nil
	}
	previous := next.BackupRecoveryID
	next.BackupRecoveryID = uuid.NewString()
	path := s.backupRecoveryPath(next.BackupRecoveryID)
	point, err := json.Marshal(recovery)
	if err != nil || privateWrite(path, point) != nil {
		return fmt.Errorf("保存导入前恢复点失败")
	}
	if err := s.store.Replace(next); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("保存导入草案失败")
	}
	if uuid.Validate(previous) == nil {
		_ = os.Remove(s.backupRecoveryPath(previous))
	}
	return nil
}
