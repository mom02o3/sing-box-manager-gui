package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
)

const networkSetup = "/usr/sbin/networksetup"

type macDesktopProxy struct{}

func openDesktopProxyBackend(driver string) (desktopProxyBackend, error) {
	if driver != "" && driver != "networksetup" {
		return nil, fmt.Errorf("原系统代理设置不属于 macOS")
	}
	return macDesktopProxy{}, nil
}

func (macDesktopProxy) name() string { return "networksetup" }

type macWebProxy struct {
	Enabled       bool
	Host          string
	Port          string
	Authenticated bool
}

func (p macDesktopProxy) plan(ctx context.Context, address string) ([]proxySetting, error) {
	service, err := activeMacNetworkService(ctx)
	if err != nil {
		return nil, err
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	web, _ := json.Marshal(macWebProxy{Enabled: true, Host: host, Port: port})
	return []proxySetting{
		{Scope: service, Key: "webproxy", Value: string(web)},
		{Scope: service, Key: "securewebproxy", Value: string(web)},
		{Scope: service, Key: "bypass", Value: "localhost\n127.0.0.1\n::1"},
		{Scope: service, Key: "autoproxy", Value: "off"},
		{Scope: service, Key: "proxyautodiscovery", Value: "off"},
	}, nil
}

func activeMacNetworkService(ctx context.Context) (string, error) {
	var device string
	for _, args := range [][]string{{"-n", "get", "default"}, {"-n", "get", "-inet6", "default"}} {
		if route, err := proxyCommand(ctx, "/sbin/route", args...); err == nil {
			device = macProxyFields(route)["interface"]
			if device != "" {
				break
			}
		}
	}
	if device == "" {
		return "", fmt.Errorf("无法识别 macOS 的默认网络接口")
	}
	services, err := proxyCommand(ctx, networkSetup, "-listnetworkserviceorder")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(services, "\n\n") {
		lines := strings.Split(strings.TrimSpace(line), "\n")
		for i := 1; i < len(lines); i++ {
			_, suffix, ok := strings.Cut(lines[i], "Device: ")
			if !ok || strings.TrimSuffix(strings.TrimSpace(suffix), ")") != device {
				continue
			}
			prefix, service, ok := strings.Cut(lines[i-1], ") ")
			if ok && prefix != "(*)" && prefix != "(*" && service != "" {
				return service, nil
			}
		}
	}
	return "", fmt.Errorf("找不到接口 %s 对应的 macOS 网络服务", device)
}

func macProxyFields(output string) map[string]string {
	fields := make(map[string]string)
	for _, line := range strings.Split(output, "\n") {
		if key, value, ok := strings.Cut(line, ":"); ok {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return fields
}

func (macDesktopProxy) read(ctx context.Context, settings []proxySetting) ([]proxySetting, error) {
	actual := make([]proxySetting, 0, len(settings))
	for _, entry := range settings {
		switch entry.Key {
		case "webproxy", "securewebproxy":
			output, err := proxyCommand(ctx, networkSetup, "-get"+entry.Key, entry.Scope)
			if err != nil {
				return nil, err
			}
			fields := macProxyFields(output)
			if fields["Enabled"] != "Yes" && fields["Enabled"] != "No" {
				return nil, fmt.Errorf("无法读取 macOS 的 %s 设置", entry.Key)
			}
			value := macWebProxy{Enabled: fields["Enabled"] == "Yes", Host: fields["Server"], Port: fields["Port"], Authenticated: fields["Authenticated Proxy Enabled"] == "1" || fields["Authenticated Proxy Enabled"] == "Yes"}
			// networksetup retains the last address when a proxy is turned
			// off. An originally empty address only requires disabling it.
			var expected macWebProxy
			if json.Unmarshal([]byte(entry.Value), &expected) == nil && !expected.Enabled && !value.Enabled && expected.Host == "" {
				value.Host, value.Port = expected.Host, expected.Port
			}
			raw, _ := json.Marshal(value)
			entry.Value = string(raw)
		case "autoproxy", "proxyautodiscovery":
			command := "-getautoproxyurl"
			if entry.Key == "proxyautodiscovery" {
				command = "-getproxyautodiscovery"
			}
			output, err := proxyCommand(ctx, networkSetup, command, entry.Scope)
			if err != nil {
				return nil, err
			}
			fields := macProxyFields(output)
			mode := fields["Enabled"]
			if entry.Key == "proxyautodiscovery" {
				mode = fields["Auto Proxy Discovery"]
			}
			switch mode {
			case "Yes", "On":
				entry.Value = "on"
			case "No", "Off":
				entry.Value = "off"
			default:
				return nil, fmt.Errorf("无法读取 macOS 的 %s 设置", entry.Key)
			}
		case "bypass":
			output, err := proxyCommand(ctx, networkSetup, "-getproxybypassdomains", entry.Scope)
			if err != nil {
				return nil, err
			}
			entry.Value = strings.TrimSpace(output)
			if strings.Contains(entry.Value, "aren't any bypass domains") || strings.Contains(entry.Value, "are no bypass domains") {
				entry.Value = ""
			}
		default:
			return nil, fmt.Errorf("未知的 macOS 代理选项 %q", entry.Key)
		}
		actual = append(actual, entry)
	}
	return actual, nil
}

func (p macDesktopProxy) write(ctx context.Context, settings []proxySetting) error {
	// networksetup does not expose saved proxy passwords for restoration.
	current, err := p.read(ctx, settings)
	if err != nil {
		return err
	}
	for _, entry := range current {
		if entry.Key == "webproxy" || entry.Key == "securewebproxy" {
			var value macWebProxy
			if json.Unmarshal([]byte(entry.Value), &value) == nil && value.Authenticated {
				return fmt.Errorf("macOS 网络服务 %s 使用了需认证的代理，无法完整恢复其密码", entry.Scope)
			}
		}
	}
	for _, entry := range settings {
		var args []string
		switch entry.Key {
		case "webproxy", "securewebproxy":
			var value macWebProxy
			if err := json.Unmarshal([]byte(entry.Value), &value); err != nil {
				return err
			}
			port, _ := strconv.Atoi(value.Port)
			if value.Host != "" && port > 0 {
				if _, err := proxyCommand(ctx, networkSetup, "-set"+entry.Key, entry.Scope, value.Host, value.Port, "off"); err != nil {
					return err
				}
			}
			mode := "off"
			if value.Enabled {
				mode = "on"
			}
			args = []string{"-set" + entry.Key + "state", entry.Scope, mode}
		case "bypass":
			domains := strings.Fields(entry.Value)
			if len(domains) == 0 {
				domains = []string{"Empty"}
			}
			args = append([]string{"-setproxybypassdomains", entry.Scope}, domains...)
		case "autoproxy":
			args = []string{"-setautoproxystate", entry.Scope, entry.Value}
		case "proxyautodiscovery":
			args = []string{"-setproxyautodiscovery", entry.Scope, entry.Value}
		}
		if _, err := proxyCommand(ctx, networkSetup, args...); err != nil {
			return fmt.Errorf("无法修改 macOS 网络服务 %s 的代理设置: %w", entry.Scope, err)
		}
	}
	return nil
}
