package api

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/builder"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

type finalOutboundInfo struct {
	Options   []string `json:"options,omitempty"`
	ManagedBy string   `json:"managed_by,omitempty"`
	Target    string   `json:"target,omitempty"`
}

func finalOutboundOptions(data *storage.AppData) []string {
	return builder.NewConfigBuilder(data.Settings, data.EnabledNodes(), data.Filters, nil, nil).FinalOutboundOptions()
}

func (s *Server) getFinalOutbound(c *gin.Context) {
	data := s.store.Snapshot()
	var result finalOutboundInfo
	switch {
	case data.Settings.ProxyPlan != nil:
		result = finalOutboundInfo{ManagedBy: "proxy_plan", Target: data.Settings.ProxyPlan.Primary}
	case data.Settings.ImportedPolicy != nil:
		result = finalOutboundInfo{ManagedBy: "imported_policy", Target: data.Settings.ImportedPolicy.Final}
	default:
		result.Options = finalOutboundOptions(data)
	}
	c.JSON(http.StatusOK, gin.H{"data": result})
}

func (s *Server) validateFinalOutboundChange(previous, settings *storage.Settings) error {
	// Preserve existing values (including legacy empty defaults) on unrelated saves.
	if settings.FinalOutbound == previous.FinalOutbound || settings.FinalOutbound == "" || settings.ProxyPlan != nil || settings.ImportedPolicy != nil {
		return nil
	}
	data := s.store.Snapshot()
	data.Settings = settings
	if !slices.Contains(finalOutboundOptions(data), settings.FinalOutbound) {
		return fmt.Errorf("默认出站 %q 不在候选列表中，请重新选择", settings.FinalOutbound)
	}
	return nil
}
