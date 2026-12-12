package api

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/logger"
)

func desktopProxyWriteContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func (s *Server) getDesktopSystemProxy(c *gin.Context) {
	if !s.operationMu.TryLock() {
		c.JSON(409, gin.H{"error": "正在切换内核或系统代理"})
		return
	}
	defer s.operationMu.Unlock()
	c.JSON(200, s.desktopSystemProxyStatus())
}

func (s *Server) desktopSystemProxyStatus() desktopProxyStatus {
	status := s.desktopProxy.status()
	if status.Available && !status.Enabled && !status.RestorePending {
		address, err := s.desktopProxyAddress()
		if err != nil {
			status.Reason = err.Error()
		} else {
			status.Address = address
		}
	}
	return status
}

func (s *Server) setDesktopSystemProxy(c *gin.Context) {
	var request struct {
		Enabled *bool `json:"enabled"`
	}
	if c.ShouldBindJSON(&request) != nil || request.Enabled == nil {
		c.JSON(400, gin.H{"error": "需要布尔值 enabled"})
		return
	}
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	if s.desktopStopping {
		c.JSON(409, gin.H{"error": "桌面应用正在退出"})
		return
	}
	ctx, cancel := desktopProxyWriteContext()
	defer cancel()
	var err error
	if *request.Enabled {
		err = s.enableDesktopSystemProxy(ctx)
	} else {
		err = s.desktopProxy.restore(ctx)
	}
	if err != nil {
		c.JSON(400, gin.H{"error": err.Error()})
		return
	}
	c.JSON(200, s.desktopSystemProxyStatus())
}

func (s *Server) enableDesktopSystemProxy(ctx context.Context) error {
	address, err := s.desktopProxyAddress()
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("无法连接本机 mixed 代理 %s: %w", address, err)
	}
	_ = conn.Close()
	return s.desktopProxy.enable(ctx, address)
}

func (s *Server) desktopProxyAddress() (string, error) {
	if !s.processManager.IsRunning() {
		return "", fmt.Errorf("请先启动 sing-box")
	}
	inbound, err := s.appliedMixedInbound()
	if err != nil {
		return "", err
	}
	proxy := inbound.proxyURL()
	if !net.ParseIP(proxy.Hostname()).IsLoopback() || len(inbound.Users) > 0 || inbound.TLS.Enabled {
		return "", fmt.Errorf("系统代理需要本机回环可访问的无认证 HTTP mixed 入站")
	}
	return proxy.Host, nil
}

// Recover settings left by an interrupted desktop session before serving
// requests. Then release the proxy if its kernel or listener goes away.
func (s *Server) StartDesktopProxyMonitor(ctx context.Context) {
	s.operationMu.Lock()
	recovery, cancel := desktopProxyWriteContext()
	err := s.desktopProxy.restore(recovery)
	cancel()
	s.operationMu.Unlock()
	if err != nil {
		logger.Printf("恢复桌面系统代理失败: %v", err)
	}

	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.reconcileDesktopProxy(ctx)
			}
		}
	}()
}

func (s *Server) reconcileDesktopProxy(ctx context.Context) {
	if !s.operationMu.TryLock() {
		return
	}
	defer s.operationMu.Unlock()
	if s.desktopStopping || s.desktopProxy.active == "" {
		return
	}
	if address, err := s.desktopProxyAddress(); err == nil && address == s.desktopProxy.active {
		return
	}
	previousError := s.desktopProxy.recoveryError
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.desktopProxy.restore(ctx); err != nil && (previousError == nil || previousError.Error() != err.Error()) {
		logger.Printf("释放桌面系统代理失败: %v", err)
	}
}
