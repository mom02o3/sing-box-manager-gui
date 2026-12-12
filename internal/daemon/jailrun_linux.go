//go:build linux

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xiaobei/singbox-manager/internal/logger"
)

const jailRunName = "jail-run"

type jailRunMarker struct {
	Version     string `json:"version,omitempty"`
	SHA256      string `json:"sha256"`
	InstalledAt string `json:"installed_at"`
	Source      string `json:"source"`
}

// JailRunSource 返回随包分发的 jail-run：优先 SBM_JAIL_RUN_SOURCE（桌面外壳传入），
// 否则取 sbm 可执行文件同目录。
func JailRunSource() string {
	if path := os.Getenv("SBM_JAIL_RUN_SOURCE"); path != "" {
		return path
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), jailRunName)
}

// JailRunTarget 返回安装到用户 PATH 的路径（~/.local/bin/jail-run）。
func JailRunTarget() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "bin", jailRunName)
}

// ValidateJailRun 确认随包分发的 jail-run 存在且可执行。
func ValidateJailRun() error {
	source := JailRunSource()
	if source == "" {
		return fmt.Errorf("未找到 jail-run 组件")
	}
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("未找到 jail-run 组件（%s）：%w", source, err)
	}
	if info.IsDir() || info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("jail-run 组件不可执行：%s", source)
	}
	return nil
}

// InstallJailRun 把随包分发的 jail-run 装到当前用户的 ~/.local/bin。
// 每个用户各自一份；已安装且内容一致时跳过；目标存在但不是本应用安装的先备份为 jail-run.pre-sbm。
// version 是安装它的 sbm 版本，只写进标记文件便于排查；是否需要重装仍以 sha256 为准。
func InstallJailRun(version string) (string, error) {
	if err := ValidateJailRun(); err != nil {
		return "", err
	}
	source, target := JailRunSource(), JailRunTarget()
	if target == "" {
		return "", fmt.Errorf("无法确定用户目录，无法安装 jail-run")
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("创建 %s 失败：%w", dir, err)
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		return "", fmt.Errorf("读取 jail-run 组件失败：%w", err)
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	marker := filepath.Join(dir, ".sbm-"+jailRunName+".json")

	markerOK := false
	if installed, err := readJailRunMarker(marker); err == nil {
		markerOK = true
		if installed.SHA256 == digest {
			if info, err := os.Stat(target); err == nil && !info.IsDir() {
				return target, nil
			}
		}
	}
	if !markerOK {
		if _, err := os.Stat(target); err == nil {
			backup := target + ".pre-sbm"
			if _, err := os.Stat(backup); os.IsNotExist(err) {
				if err := os.Rename(target, backup); err != nil {
					return "", fmt.Errorf("备份已有的 %s 失败：%w", target, err)
				}
				logger.Printf("已把现有的 %s 备份为 %s", target, backup)
			}
		}
	}

	if err := atomicWrite(target, raw, 0755); err != nil {
		return "", fmt.Errorf("安装 jail-run 失败：%w", err)
	}
	record, err := json.Marshal(jailRunMarker{
		Version:     version,
		SHA256:      digest,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
		Source:      source,
	})
	if err != nil {
		return "", err
	}
	if err := atomicWrite(marker, record, 0600); err != nil {
		return "", fmt.Errorf("写 jail-run 标记失败：%w", err)
	}
	return target, nil
}

func readJailRunMarker(path string) (jailRunMarker, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return jailRunMarker{}, err
	}
	var marker jailRunMarker
	if err := json.Unmarshal(raw, &marker); err != nil {
		return jailRunMarker{}, err
	}
	if marker.SHA256 == "" {
		return jailRunMarker{}, fmt.Errorf("jail-run 标记缺少 sha256")
	}
	return marker, nil
}
