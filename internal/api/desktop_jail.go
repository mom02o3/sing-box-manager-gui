package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/daemon"
)

// getDesktopJail 报告桌面应用是否提供 jail 功能及其开关状态（仅桌面注册）。
func (s *Server) getDesktopJail(c *gin.Context) {
	available := s.jailAvailable()
	response := gin.H{
		"available": available,
		"enabled":   available && s.jailEnabled(),
		"reason":    s.jailReason(),
	}
	if path := daemon.JailRunTarget(); path != "" {
		response["installed_path"] = path
	}
	c.JSON(http.StatusOK, gin.H{"data": response})
}
