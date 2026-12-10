package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"

	"github.com/xiaobei/singbox-manager/internal/tuncap"
)

func (pm *ProcessManager) checkDesktopTunCandidate(raw []byte) error {
	if !pm.desktop || (runtime.GOOS != "windows" && runtime.GOOS != "darwin") ||
		tuncap.DetectDesktop(pm.singboxPath).Available || !configHasTun(raw) {
		return nil
	}
	_, err := elevatedTunConfig(raw)
	return err
}

// elevatedTunConfig keeps the administrator-owned runner on the managed config
// surface. The privileged core receives the same JSON object we checked instead
// of reparsing raw input with potentially ambiguous duplicate keys.
func elevatedTunConfig(raw []byte) ([]byte, error) {
	var config map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&config); err != nil || config == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("管理员 TUN 配置须为单个 JSON 对象")
	}
	if err := checkElevatedTunFields(config, ""); err != nil {
		return nil, err
	}
	approved, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	if !configHasTun(approved) {
		return nil, fmt.Errorf("管理员 TUN 配置需要 TUN 入站")
	}
	return approved, nil
}

func checkElevatedTunFields(value any, path string) error {
	switch node := value.(type) {
	case []any:
		for _, item := range node {
			if err := checkElevatedTunFields(item, path); err != nil {
				return err
			}
		}
	case map[string]any:
		kind, _ := node["type"].(string)
		for key, value := range node {
			field := strings.ToLower(key)
			qualified := field
			if path != "" {
				qualified = path + "." + field
			}
			if field == "type" && (key != field || strings.EqualFold(kind, "tor")) {
				return fmt.Errorf("管理员 TUN 不支持 %s", qualified)
			}
			if field == "headers" || qualified == "dns.servers.predefined" {
				continue // These dictionaries contain HTTP header names or host names.
			}
			if !emptyElevatedTunOption(value) && !allowedElevatedTunField(node, value, field, qualified, path, kind) {
				return fmt.Errorf("管理员 TUN 不支持 %s，请移除该选项后重新应用", qualified)
			}
			if err := checkElevatedTunFields(value, qualified); err != nil {
				return err
			}
		}
	}
	return nil
}

func emptyElevatedTunOption(value any) bool {
	switch option := value.(type) {
	case nil:
		return true
	case string:
		return option == ""
	case []any:
		return len(option) == 0
	}
	return false
}

func allowedElevatedTunField(node map[string]any, value any, field, qualified, parent, kind string) bool {
	switch qualified {
	case "services", "certificate_providers", "network_namespaces", "experimental.debug", "experimental.v2ray_api",
		"log.output", "experimental.clash_api.cache_file", "experimental.clash_api.external_ui",
		"experimental.clash_api.external_ui_download_url":
		return false
	case "experimental.clash_api.external_controller":
		address, _ := value.(string)
		host, _, err := net.SplitHostPort(address)
		secret, _ := node["secret"].(string)
		return err == nil && secret != "" && (host == "localhost" || net.ParseIP(host).IsLoopback())
	case "experimental.cache_file":
		_, ok := value.(map[string]any)
		return ok
	case "experimental.cache_file.path":
		return value == "cache.db"
	case "dns.servers.path":
		return kind == "https" || kind == "h3" || kind == "http3"
	}
	switch field {
	case "process_path":
		return true // Route matcher, not a file opened by the core.
	case "path":
		return strings.HasSuffix(parent, ".transport") &&
			(kind == "http" || kind == "ws" || kind == "httpupgrade")
	case "file", "directory", "netns", "network_namespace", "unix_socket":
		return false
	}
	return !strings.HasSuffix(field, "_path") && !strings.HasSuffix(field, "_file") &&
		!strings.HasSuffix(field, "_files") && !strings.HasSuffix(field, "_dir") &&
		!strings.HasSuffix(field, "_directory")
}
