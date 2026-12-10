package daemon

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

const (
	tunStart = byte(1)
	tunStop  = byte(2)
	tunStat  = byte(3)
)

type desktopTunSession interface {
	start(config []byte, log *os.File) (int, error)
	pid() int
	stop() error
	close()
}

func (pm *ProcessManager) DesktopTunCapability() tuncap.Capability {
	pm.opMu.RLock()
	defer pm.opMu.RUnlock()
	capability := tuncap.DetectDesktop(pm.singboxPath)
	if capability.Available || !pm.desktop || !desktopTunAuthorizationAvailable() {
		return capability
	}
	if pm.tunSession != nil && pm.tunSession.pid() >= 0 {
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
	if tuncap.DetectDesktop(pm.singboxPath).Available {
		return nil
	}
	if pm.tunSession != nil {
		if pm.tunSession.pid() >= 0 {
			return nil
		}
		pm.tunSession.close()
		pm.tunSession = nil
	}
	session, err := authorizeDesktopTun(ctx, pm.singboxPath, pm.dataDir)
	if err != nil {
		return err
	}
	pm.tunSession = session
	return nil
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
