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
	"github.com/xiaobei/singbox-manager/internal/logger"
	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

const (
	tunStart = byte(1)
	tunStop  = byte(2)
	tunStat  = byte(3)
)

// tunDNSRuleInstallPath 是随包分发的 polkit 规则安装到的位置 (厂商目录;
// 桌面版走「包内带文件 + 首次授权时助手安装」时也装到同一路径,
// 管理员可在 /etc/polkit-1/rules.d 以更高序号覆盖)。
const tunDNSRuleInstallPath = "/usr/share/polkit-1/rules.d/49-sbm-tun-dns.rules"

// tunBoolArg 把布尔检测结果编码为助手的 "1"/"0" 参数。
func tunBoolArg(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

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

// DesktopTunSetupNeeded 报告开启 TUN 时还缺的一次性设置:
// polkit DNS 规则尚未安装时, sing-box 调用 resolvectl 会逐项弹出授权框。
// 非 Linux 桌面恒为 false。
func (pm *ProcessManager) DesktopTunSetupNeeded() bool {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	if !pm.desktop {
		return false
	}
	return tunDNSRuleNeeded()
}

func (pm *ProcessManager) AuthorizeDesktopTun(ctx context.Context) error {
	pm.opMu.Lock()
	defer pm.opMu.Unlock()
	if !pm.desktop || !desktopTunAuthorizationAvailable() {
		return fmt.Errorf("当前平台不提供此 TUN 授权方式")
	}
	if pm.tunSession != nil {
		return nil
	}
	capable := tuncap.DetectDesktop(pm.singboxPath).Available
	if capable && !tunDNSRuleNeeded() {
		return nil
	}
	session, err := authorizeDesktopTun(ctx, pm.singboxPath, pm.dataDir)
	if err != nil {
		if capable {
			// 已经能创建 TUN：这次授权只为补装 DNS 规则，装不上只是继续逐项弹窗，
			// 不能因此挡住开启 TUN。
			logger.Printf("未能安装 TUN DNS polkit 规则（%v），sing-box 设置系统 DNS 时仍会逐项请求授权", err)
			return nil
		}
		return err
	}
	if !capable {
		pm.tunSession = session
		return nil
	}
	// 已具备创建 TUN 的能力（例如桌面应用以 root 运行）：助手只为装规则而来，
	// 装完即结束会话，不给桌面留一个常驻 root 进程。
	session.close()
	if tunDNSRuleNeeded() {
		logger.Printf("未能安装 TUN DNS polkit 规则到 %s，sing-box 设置系统 DNS 时仍会逐项请求授权", tunDNSRuleInstallPath)
		return nil
	}
	logger.Printf("已安装 TUN DNS polkit 规则到 %s，sing-box 设置系统 DNS 时不再重复弹窗", tunDNSRuleInstallPath)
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
