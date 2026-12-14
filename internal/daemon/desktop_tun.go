package daemon

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/xiaobei/singbox-manager/internal/builder"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

const (
	tunStart = byte(1)
	tunStop  = byte(2)
	tunStat  = byte(3)
)

type desktopTunSession interface {
	start(config []byte, log *os.File) (int, error)
	pid() (int, error)
	stop() error
	close()
}

// DesktopTunCapability 报告桌面应用创建 TUN 的能力：
// 已持有授权会话时直接可用，否则提示向系统申请授权。
func (pm *ProcessManager) DesktopTunCapability() tuncap.Capability {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	capability := tuncap.DetectDesktop(pm.singboxPath)
	if capability.Available || !pm.desktop || !desktopTunAuthorizationAvailable() {
		return capability
	}
	if pm.tunSession != nil {
		// 会话仍在：无需再次授权，可直接启动 TUN 内核。
		return tuncap.Capability{Available: true}
	}
	capability.CanAuthorize = true
	capability.Hint = "在桌面应用中请求系统授权"
	return capability
}

func (pm *ProcessManager) AuthorizeDesktopTun(ctx context.Context) error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	if !pm.desktop || !desktopTunAuthorizationAvailable() {
		return fmt.Errorf("当前平台不提供此 TUN 授权方式")
	}
	if tuncap.DetectDesktop(pm.singboxPath).Available || pm.tunSession != nil {
		return nil
	}
	session, err := authorizeDesktopTun(ctx, pm.singboxPath, pm.dataDir)
	if err != nil {
		return err
	}
	pm.tunSession = session
	return nil
}

// stopDesktopTunCore 停止系统授权助手启动的内核。
// 先走仍然活着的授权会话；会话失效时按身份直接终止（Linux 助手以请求用户身份运行内核），
// 最后才请求一次系统授权，由提权助手校验并结束遗留的 root 内核。
func (pm *ProcessManager) stopDesktopTunCore(id processIdentity) error {
	var cause error
	if pm.tunSession != nil {
		if err := pm.tunSession.stop(); err == nil {
			pm.clearIdentity(id)
			return nil
		} else {
			cause = err
			// 会话已不可用：关闭后助手会退出，并停止它自己启动的内核。
			pm.tunSession.close()
			pm.tunSession = nil
			if waitProcessExit(id.PID, 3*time.Second) {
				pm.clearIdentity(id)
				return nil
			}
		}
	}
	// 只有确认该 PID 仍是助手创建的内核才用普通权限终止，避免 PID 复用后误杀无关进程。
	if verifyTunCorePid(id.PID) {
		if err := terminateTunCore(id.PID); err == nil {
			pm.clearIdentity(id)
			return nil
		} else if cause == nil {
			cause = err
		}
	}
	if err := stopDesktopTunElevated(pm.singboxPath, id.PID); err != nil {
		return fmt.Errorf("无法停止已授权的 TUN 内核（PID %d）：%v；请退出桌面应用后重试", id.PID, joinTunErrors(cause, err))
	}
	if !waitProcessExit(id.PID, 5*time.Second) {
		return fmt.Errorf("已请求系统授权，但 TUN 内核（PID %d）仍在运行", id.PID)
	}
	pm.clearIdentity(id)
	return nil
}

// joinTunErrors 合并会话错误与提权兜底错误，供界面一次说明失败原因。
func joinTunErrors(cause, elevation error) error {
	switch {
	case cause == nil:
		return elevation
	case elevation == nil:
		return cause
	default:
		return fmt.Errorf("%v；%v", cause, elevation)
	}
}

func writeTunFrame(w io.Writer, data []byte) error {
	if err := binary.Write(w, binary.BigEndian, uint32(len(data))); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

func readTunFrame(r io.Reader, limit uint32) ([]byte, error) {
	var size uint32
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return nil, err
	}
	if size > limit {
		return nil, fmt.Errorf("TUN 控制消息超出大小限制")
	}
	data := make([]byte, size)
	_, err := io.ReadFull(r, data)
	return data, err
}

func (pm *ProcessManager) CloseDesktopTun() {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	if pm.tunSession != nil {
		pm.tunSession.close()
		pm.tunSession = nil
	}
}

func configHasTun(raw []byte) bool {
	var config struct {
		Inbounds []struct {
			Type string `json:"type"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(raw, &config) == nil {
		for _, inbound := range config.Inbounds {
			if inbound.Type == "tun" {
				return true
			}
		}
	}
	return false
}

// configHasJailInbound 报告配置里是否存在 jail 相关的 tun 入站。
func configHasJailInbound(raw []byte) bool {
	var config struct {
		Inbounds []struct {
			Type  string `json:"type"`
			Tag   string `json:"tag"`
			Netns string `json:"netns"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return false
	}
	for _, inbound := range config.Inbounds {
		if inbound.Type != "tun" {
			continue
		}
		if inbound.Netns == builder.JailNetnsTag || inbound.Tag == builder.JailTunTag {
			return true
		}
	}
	return false
}

// configJailNetnsPath 返回配置里 jail 命名空间的 path（没有则为空）。
func configJailNetnsPath(raw []byte) string {
	var config struct {
		NetworkNamespaces []struct {
			Tag  string `json:"tag"`
			Path string `json:"path"`
		} `json:"network_namespaces"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return ""
	}
	for _, ns := range config.NetworkNamespaces {
		if ns.Tag == builder.JailNetnsTag {
			return ns.Path
		}
	}
	return ""
}

// configHasHostTun 报告配置里是否存在宿主网络命名空间里的 tun 入站；jail-tun 不算。
func configHasHostTun(raw []byte) bool {
	var config struct {
		Inbounds []struct {
			Type  string `json:"type"`
			Tag   string `json:"tag"`
			Netns string `json:"netns"`
		} `json:"inbounds"`
	}
	if json.Unmarshal(raw, &config) != nil {
		return false
	}
	for _, inbound := range config.Inbounds {
		if inbound.Type != "tun" {
			continue
		}
		if inbound.Netns == builder.JailNetnsTag || inbound.Tag == builder.JailTunTag {
			continue
		}
		return true
	}
	return false
}
