package api

import (
	"errors"
	"time"

	"github.com/xiaobei/singbox-manager/internal/logger"
)

// errAgentWriteBlocked 表示 Agent 变更日志不可用或仍有变更未恢复，此时不能自动拉起内核。
var errAgentWriteBlocked = errors.New("Agent 变更日志不可用或仍有变更需要恢复")

// coreRestartPolicy 控制内核意外退出后的自动重启：退避间隔、单次退出的尝试上限，
// 以及滑动窗口内的重启次数上限（识别“启动后立刻崩溃”的循环）。测试可调小。
type coreRestartPolicy struct {
	baseDelay   time.Duration
	maxDelay    time.Duration
	maxTries    int
	window      time.Duration
	maxInWindow int
}

func defaultCoreRestartPolicy() coreRestartPolicy {
	return coreRestartPolicy{
		baseDelay:   time.Second,
		maxDelay:    30 * time.Second,
		maxTries:    5,
		window:      5 * time.Minute,
		maxInWindow: 3,
	}
}

// coreRestartState 守护自动重启的排程状态；全部字段由 Server.operationMu 保护。
type coreRestartState struct {
	// pending 表示已排程一个重启协程，避免同一时刻重复排程。
	pending bool
	// token 在用户显式停止或应用退出时递增，让已排队的重启失效。
	token int
	// history 记录自动重启成功的时刻，用于阻止连续崩溃时的无限重启。
	history []time.Time
}

// onCoreUnexpectedExit 由进程管理器在确认非主动停止的内核退出后调用。
// 只负责检查策略并排程；真正的启动在 operationMu 下进行，与用户操作和配置事务串行。
func (s *Server) onCoreUnexpectedExit(pid int, reason string) {
	if !s.store.GetSettings().AutoRestartSingBox {
		logger.Printf("sing-box（PID %d）意外退出后未自动重启：自动重启已关闭，可在设置 → 自动化中开启", pid)
		return
	}
	s.operationMu.Lock()
	if s.desktopStopping || s.coreRestart.pending {
		s.operationMu.Unlock()
		return
	}
	policy := s.coreRestartPolicy
	now := time.Now()
	recent := make([]time.Time, 0, len(s.coreRestart.history))
	for _, at := range s.coreRestart.history {
		if now.Sub(at) < policy.window {
			recent = append(recent, at)
		}
	}
	s.coreRestart.history = recent
	if len(s.coreRestart.history) >= policy.maxInWindow {
		s.operationMu.Unlock()
		logger.Printf("sing-box 在 %s 内已自动重启 %d 次（PID %d 再次退出：%s），疑似启动后立即崩溃，停止自动重启；请检查配置或内核后手动启动",
			policy.window, len(s.coreRestart.history), pid, reason)
		return
	}
	s.coreRestart.pending = true
	token := s.coreRestart.token
	s.operationMu.Unlock()
	go s.restartCoreAfterExit(token, pid, reason)
}

// restartCoreAfterExit 按退避重试启动已应用配置，直到成功、次数用尽或被用户取消。
func (s *Server) restartCoreAfterExit(token, pid int, reason string) {
	policy := s.coreRestartPolicy
	delay := policy.baseDelay
	for attempt := 1; attempt <= policy.maxTries; attempt++ {
		time.Sleep(delay)
		s.operationMu.Lock()
		if s.desktopStopping || s.coreRestart.token != token || !s.store.GetSettings().AutoRestartSingBox {
			s.clearCoreRestartLocked(token)
			s.operationMu.Unlock()
			return
		}
		if s.processManager.IsRunning() {
			s.clearCoreRestartLocked(token)
			s.operationMu.Unlock()
			return
		}
		err := s.startCoreLocked()
		if err == nil {
			s.coreRestart.history = append(s.coreRestart.history, time.Now())
			s.coreRestart.pending = false
			s.operationMu.Unlock()
			logger.Printf("已自动重启 sing-box（此前 PID %d 意外退出：%s，第 %d 次尝试）", pid, reason, attempt)
			return
		}
		s.operationMu.Unlock()
		logger.Printf("自动重启 sing-box 失败（第 %d/%d 次）：%v", attempt, policy.maxTries, err)
		if delay < policy.maxDelay {
			delay *= 2
			if delay > policy.maxDelay {
				delay = policy.maxDelay
			}
		}
	}
	s.operationMu.Lock()
	s.clearCoreRestartLocked(token)
	s.operationMu.Unlock()
	logger.Printf("sing-box 自动重启连续失败 %d 次，已停止重试；请检查配置或内核后在服务页手动启动", policy.maxTries)
}

// clearCoreRestartLocked 只在 token 仍匹配时清理排程标记，避免旧协程清掉新排程。
func (s *Server) clearCoreRestartLocked(token int) {
	if s.coreRestart.token == token {
		s.coreRestart.pending = false
	}
}

// cancelCoreRestartLocked 使用户的显式停止或应用退出让已排队的自动重启失效。
func (s *Server) cancelCoreRestartLocked() {
	s.coreRestart.token++
	s.coreRestart.pending = false
}

// startCoreLocked 按部署形态启动已应用配置；调用方需持有 operationMu。
func (s *Server) startCoreLocked() error {
	if s.desktop {
		return s.startInstalledDesktopCore()
	}
	settings := s.store.GetSettings()
	if s.agentWriteBlocked() {
		return errAgentWriteBlocked
	}
	if err := s.requireGatewayState(settings); err != nil {
		return err
	}
	return s.processManager.Start()
}
