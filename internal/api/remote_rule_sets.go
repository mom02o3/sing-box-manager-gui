package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/service"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

type remoteRuleSetScheduler struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func (s *Server) startRemoteRuleSetUpdates() {
	updates := &s.ruleSetUpdates
	updates.mu.Lock()
	defer updates.mu.Unlock()
	if updates.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	updates.cancel, updates.done = cancel, done
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			s.refreshDueRemoteRuleSets(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *Server) stopRemoteRuleSetUpdates() {
	updates := &s.ruleSetUpdates
	updates.mu.Lock()
	defer updates.mu.Unlock()
	if updates.cancel != nil {
		updates.cancel()
		<-updates.done
		updates.cancel, updates.done = nil, nil
	}
}

type remoteRuleSetDownload struct {
	target    storage.RemoteRuleSetTarget
	source    storage.CustomRuleSetSource
	checkedAt time.Time
	err       error
}

func downloadRemoteRuleSet(ctx context.Context, target storage.RemoteRuleSetTarget) remoteRuleSetDownload {
	source, err := service.FetchRemoteRuleSet(ctx, target.Remote.URL)
	return remoteRuleSetDownload{target: target, source: source, checkedAt: time.Now().UTC(), err: err}
}

func (s *Server) refreshRemoteRuleSet(c *gin.Context) {
	data := s.store.Snapshot()
	tag := c.Param("tag")
	index := slices.IndexFunc(data.CustomRuleSets, func(set storage.CustomRuleSet) bool { return set.Tag == tag })
	if index < 0 {
		c.JSON(404, gin.H{"error": "自定义规则集不存在，请刷新"})
		return
	}
	set := data.CustomRuleSets[index]
	if set.Remote == nil {
		c.JSON(400, gin.H{"error": "该规则集使用本地 JSON 来源"})
		return
	}
	ctx := c.Request.Context()
	result := downloadRemoteRuleSet(ctx, storage.RemoteRuleSetTarget{Tag: tag, Remote: *set.Remote})
	if ctx.Err() != nil {
		return
	}
	application, warning, references, err := s.saveRemoteRuleSetDownloads(data, []remoteRuleSetDownload{result})
	if err != nil {
		c.JSON(500, gin.H{"error": err.Error()})
		return
	}
	response := gin.H{"data": customRuleSetSummaries(data, references), "application": application, "warning": warning}
	if refreshError := data.CustomRuleSets[index].Remote.LastError; refreshError != "" {
		response["refresh_error"] = refreshError
	}
	c.JSON(http.StatusOK, response)
}

func (s *Server) refreshDueRemoteRuleSets(ctx context.Context, now time.Time) {
	due := s.store.DueRemoteRuleSets(now)
	if len(due) == 0 || ctx.Err() != nil || s.agentWriteBlocked() || s.configPatchPublicationPending() {
		return
	}
	downloads := make([]remoteRuleSetDownload, 0, len(due))
	for _, set := range due {
		downloads = append(downloads, downloadRemoteRuleSet(ctx, set))
		if ctx.Err() != nil {
			return
		}
	}
	// 下载期间允许界面修改规则集，写入前重新检查来源和刷新状态。
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if ctx.Err() != nil || s.agentWriteBlocked() || s.configPatchPublicationPending() {
		return
	}
	_, warning, _, err := s.saveRemoteRuleSetDownloads(s.store.Snapshot(), downloads)
	if err != nil {
		logger.Printf("保存远程规则集更新结果失败: %v", err)
	} else if warning != "" {
		logger.Println(warning)
	}
}

// saveRemoteRuleSetDownloads 由持有 writeMu 的调用方执行。一批更新最多尝试应用一次。
func (s *Server) saveRemoteRuleSetDownloads(data *storage.AppData, downloads []remoteRuleSetDownload) (application, warning string, references map[string][]string, err error) {
	references = s.customRuleSetPatchReferences(data)
	application = "unchanged"
	recorded := false
	type previousRuleSet struct {
		index       int
		source      storage.CustomRuleSetSource
		lastSuccess time.Time
	}
	var previousActive []previousRuleSet
	for _, download := range downloads {
		index := slices.IndexFunc(data.CustomRuleSets, func(set storage.CustomRuleSet) bool {
			return set.Tag == download.target.Tag && set.Remote != nil && *set.Remote == download.target.Remote
		})
		if index < 0 {
			continue
		}
		set := &data.CustomRuleSets[index]
		remote := set.Remote
		recorded = true
		remote.LastAttemptAt = download.checkedAt
		if download.err != nil {
			remote.LastError = download.err.Error()
			continue
		}
		rulesChanged := !ruleSetRulesEqual(set.Source, download.source)
		if rulesChanged || set.Source.Version != download.source.Version {
			previous := set.Source
			set.Source = download.source
			if rulesChanged && customRuleSetInUse(data, set.Tag, references) {
				if validationErr := s.checkRemoteRuleSetCandidate(data); validationErr != nil {
					set.Source = previous
					remote.LastError = validationErr.Error()
					continue
				}
				previousActive = append(previousActive, previousRuleSet{index, previous, remote.LastSuccessAt})
			}
			application = "saved"
		}
		remote.LastSuccessAt, remote.LastError = download.checkedAt, ""
	}
	if !recorded {
		return
	}
	if err = s.store.Replace(data); err != nil {
		err = fmt.Errorf("保存远程规则集更新结果失败：%w", err)
		return
	}
	if len(previousActive) > 0 {
		var applyErr error
		application, applyErr = s.applyCustomRuleSetChange()
		if applyErr != nil {
			warning = "自动应用失败，已保留上次成功的规则集内容：" + applyErr.Error()
			for _, old := range previousActive {
				set := &data.CustomRuleSets[old.index]
				set.Source = old.source
				set.Remote.LastSuccessAt = old.lastSuccess
				set.Remote.LastError = "自动应用失败：" + applyErr.Error()
			}
			if restoreErr := s.store.Replace(data); restoreErr != nil {
				err = fmt.Errorf("自动应用失败（%v），原规则集恢复失败：%w", applyErr, restoreErr)
			}
		}
	}
	return
}

func (s *Server) checkRemoteRuleSetCandidate(data *storage.AppData) error {
	raw, err := s.buildData(data, true)
	if err == nil && (data.Settings.DeploymentRole != "gateway" || s.platform == "linux") {
		if _, versionErr := s.processManager.Version(); versionErr == nil {
			err = s.processManager.CheckConfig([]byte(raw))
		}
	}
	if err != nil {
		return fmt.Errorf("候选配置校验失败：%w", err)
	}
	return nil
}
