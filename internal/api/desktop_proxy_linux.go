package api

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"time"
)

type linuxDesktopProxy struct {
	driver string
	reader string
	writer string
}

func openDesktopProxyBackend(savedDriver string) (desktopProxyBackend, error) {
	if os.Geteuid() == 0 || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		return nil, fmt.Errorf("系统代理需要当前用户的图形桌面会话")
	}
	driver := savedDriver
	if driver == "" {
		desktop := strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP"))
		switch {
		case strings.Contains(desktop, "KDE"), os.Getenv("KDE_FULL_SESSION") == "true":
			driver = "kde"
		case desktop == "", strings.Contains(desktop, "GNOME"), strings.Contains(desktop, "CINNAMON"):
			driver = "gsettings"
		default:
			return nil, fmt.Errorf("当前 Linux 桌面环境未提供受支持的系统代理设置")
		}
	}
	switch driver {
	case "kde":
		versions := []string{"6", "5"}
		if os.Getenv("KDE_SESSION_VERSION") == "5" {
			versions = []string{"5", "6"}
		}
		for _, version := range versions {
			reader, readErr := exec.LookPath("kreadconfig" + version)
			writer, writeErr := exec.LookPath("kwriteconfig" + version)
			_, dbusErr := exec.LookPath("dbus-send")
			if readErr == nil && writeErr == nil && dbusErr == nil {
				return linuxDesktopProxy{driver: driver, reader: reader, writer: writer}, nil
			}
		}
		return nil, fmt.Errorf("KDE 系统代理需要 kreadconfig、kwriteconfig 和 dbus-send")
	case "gsettings":
		reader, err := exec.LookPath("gsettings")
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if _, err := proxyCommand(ctx, reader, "get", "org.gnome.system.proxy", "mode"); err == nil {
				return linuxDesktopProxy{driver: driver, reader: reader, writer: reader}, nil
			}
		}
		return nil, fmt.Errorf("当前桌面会话未提供可用的 GNOME 系统代理设置")
	default:
		return nil, fmt.Errorf("无法识别原系统代理设置的桌面环境")
	}
}

func (p linuxDesktopProxy) name() string { return p.driver }

func (p linuxDesktopProxy) plan(_ context.Context, address string) ([]proxySetting, error) {
	if p.driver == "kde" {
		return []proxySetting{
			{Key: "httpProxy", Value: "http://" + address},
			{Key: "httpsProxy", Value: "http://" + address},
			{Key: "socksProxy", Value: "socks://" + address},
			{Key: "NoProxyFor", Value: "localhost,127.0.0.1,::1"},
			{Key: "ReversedException", Value: "false"},
			{Key: "ProxyType", Value: "1"},
		}, nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	const base = "org.gnome.system.proxy"
	var settings []proxySetting
	for _, protocol := range []string{"http", "https", "socks"} {
		scope := base + "." + protocol
		settings = append(settings, proxySetting{Scope: scope, Key: "host", Value: "'" + host + "'"},
			proxySetting{Scope: scope, Key: "port", Value: port})
	}
	return append(settings,
		proxySetting{Scope: base + ".http", Key: "enabled", Value: "true"},
		proxySetting{Scope: base + ".http", Key: "use-authentication", Value: "false"},
		proxySetting{Scope: base, Key: "use-same-proxy", Value: "false"},
		proxySetting{Scope: base, Key: "ignore-hosts", Value: "['localhost', '127.0.0.0/8', '::1']"},
		proxySetting{Scope: base, Key: "mode", Value: "'manual'"},
	), nil
}

const missingKDEProxySetting = "singbox-manager-missing-proxy-setting"

func (p linuxDesktopProxy) read(ctx context.Context, settings []proxySetting) ([]proxySetting, error) {
	actual := make([]proxySetting, 0, len(settings))
	for _, entry := range settings {
		args := []string{"get", entry.Scope, entry.Key}
		if p.driver == "kde" {
			args = append(kdeProxyKey(entry.Key), "--default", missingKDEProxySetting)
		}
		value, err := proxyCommand(ctx, p.reader, args...)
		if err != nil {
			return nil, err
		}
		entry.Missing = p.driver == "kde" && value == missingKDEProxySetting
		entry.Value = value
		if entry.Missing {
			entry.Value = ""
		}
		actual = append(actual, entry)
	}
	return actual, nil
}

func (p linuxDesktopProxy) write(ctx context.Context, settings []proxySetting) error {
	for _, entry := range settings {
		args := []string{"set", entry.Scope, entry.Key, entry.Value}
		if p.driver == "kde" {
			args = kdeProxyKey(entry.Key)
			if entry.Missing {
				args = append(args, "--delete")
			} else {
				args = append(args, "--", entry.Value)
			}
		}
		if _, err := proxyCommand(ctx, p.writer, args...); err != nil {
			return err
		}
	}
	if p.driver == "kde" {
		_, err := proxyCommand(ctx, "dbus-send", "--session", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseSlaveConfiguration", "string:")
		return err
	}
	return nil
}

func kdeProxyKey(key string) []string {
	return []string{"--file", "kioslaverc", "--group", "Proxy Settings", "--key", key}
}
