package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/godbus/dbus/v5"
)

//go:embed resources/icon.png
var trayIcon []byte

func installTray(host *panelHost, panel url.URL, token string) bool {
	ctx, cancel := context.WithCancel(context.Background())
	menu := newTrayMenu(ctx, host, panel, token)
	options := mygo.TrayOptions{ID: "sbm-gui", Icon: trayIcon, ToolTip: appName}
	// Linux panels render the StatusNotifierItem menu themselves.
	if runtime.GOOS == "linux" {
		options.Menu = menu
	}
	tray, err := mygo.NewTray(options)
	if err != nil {
		cancel()
		log.Printf("无法启用系统托盘: %v", err)
		return false
	}
	tray.OnClick(func() { host.open("") })
	if runtime.GOOS != "linux" {
		tray.OnRightClick(func() {
			tray.SetMenu(menu)
			tray.PopUpMenu()
			tray.SetMenu(nil)
		})
	}
	mygo.App.OnQuit(cancel)
	return true
}

func confirmQuitWithoutTray(window *mygo.Window) bool {
	const quitButton = 1
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent: window, Type: mygo.MessageWarning, Title: "确认退出",
		Message: "系统托盘不可用，要退出应用吗？",
		Detail:  "退出后会停止代理内核和管理器。",
		Buttons: []string{"取消", "退出应用"}, DefaultButton: 0, CancelButton: 0,
	})
	return err == nil && result.Button == quitButton
}

// Creating a Linux tray item can succeed even when no panel displays it.
func linuxTrayHostAvailable(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return false
	}
	defer conn.Close()
	const watcher = "org.kde.StatusNotifierWatcher"
	var registered dbus.Variant
	err = conn.Object(watcher, "/StatusNotifierWatcher").CallWithContext(ctx,
		"org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart,
		watcher, "IsStatusNotifierHostRegistered").Store(&registered)
	host, _ := registered.Value().(bool)
	return err == nil && host
}

func newTrayMenu(ctx context.Context, host *panelHost, panel url.URL, token string) *mygo.Menu {
	open := func(path string) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) { host.open(path) }
	}
	items := []*mygo.MenuItem{
		{ID: "open", Label: "打开面板", Click: open("")},
		{ID: "proxies", Label: "代理", Click: open("/proxies")},
		{ID: "logs", Label: "实时日志", Click: open("/logs")},
		mygo.Separator(),
	}
	var controls []*mygo.MenuItem
	var tun, systemProxy *mygo.MenuItem
	var tunKnown bool
	var proxyStatus desktopSystemProxyResult
	var revision atomic.Uint64
	var busy bool // Accessed only on the main thread.
	setBusy := func(value bool) {
		busy = value
		if value {
			revision.Add(1)
		}
		for _, item := range controls {
			item.SetEnabled(!value)
		}
		tun.SetEnabled(!value && tunKnown)
		systemProxy.SetEnabled(!value && (proxyStatus.RestorePending || proxyStatus.Enabled || proxyStatus.Available && proxyStatus.Address != ""))
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	for _, action := range []struct{ id, label string }{
		{"start", "启动内核"}, {"stop", "停止内核"}, {"restart", "重启内核"},
	} {
		controls = append(controls, &mygo.MenuItem{ID: action.id, Label: action.label, Click: func(*mygo.MenuItem, *mygo.Window) {
			if busy {
				return
			}
			setBusy(true)
			go func() {
				err := requestCoreAction(ctx, client, panel, token, action.id)
				mygo.RunOnMain(func() {
					setBusy(false)
					if err != nil && ctx.Err() == nil {
						host.showError(action.label+"失败", err)
					}
				})
			}()
		}})
	}
	tun = &mygo.MenuItem{
		ID: "tun", Label: "TUN 模式", Type: mygo.MenuItemCheckbox, Disabled: true,
		Click: func(item *mygo.MenuItem, _ *mygo.Window) {
			enabled := item.IsChecked()
			if busy {
				item.SetChecked(!enabled)
				return
			}
			setBusy(true)
			go func() {
				result, err := requestDesktopTun(ctx, panel, token, &enabled)
				mygo.RunOnMain(func() {
					setBusy(false)
					if err == nil {
						host.notifyTun(result.Enabled)
						item.SetChecked(result.Enabled)
						return
					}
					item.SetChecked(!enabled)
					if ctx.Err() == nil {
						host.showError("切换 TUN 模式失败", err)
					}
				})
			}()
		},
	}
	applyProxyStatus := func(status desktopSystemProxyResult) {
		proxyStatus = status
		checked := status.Enabled || status.RestorePending
		if systemProxy.IsChecked() != checked {
			systemProxy.SetChecked(checked)
		}
		enabled := status.RestorePending || status.Enabled || status.Available && status.Address != ""
		if systemProxy.IsEnabled() != enabled {
			systemProxy.SetEnabled(enabled)
		}
	}
	systemProxy = &mygo.MenuItem{
		ID: "system-proxy", Label: "系统代理", Type: mygo.MenuItemCheckbox, Disabled: true,
		Click: func(item *mygo.MenuItem, _ *mygo.Window) {
			enabled := item.IsChecked()
			if busy {
				item.SetChecked(!enabled)
				return
			}
			setBusy(true)
			go func() {
				status, err := requestDesktopSystemProxy(ctx, client, panel, token, &enabled)
				mygo.RunOnMain(func() {
					setBusy(false)
					if err == nil {
						applyProxyStatus(status)
						return
					}
					item.SetChecked(!enabled)
					if ctx.Err() == nil {
						host.showError("切换系统代理失败", err)
					}
				})
			}()
		},
	}
	items = append(items, systemProxy, tun)
	items = append(items, controls...)
	items = append(items, mygo.Separator(), &mygo.MenuItem{ID: "quit", Label: "退出应用", Role: mygo.RoleQuit})
	menu := mygo.NewMenu(items)
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			pollRevision := revision.Load()
			statusCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			tunStatus, tunErr := requestDesktopTun(statusCtx, panel, token, nil)
			proxy, proxyErr := requestDesktopSystemProxy(statusCtx, client, panel, token, nil)
			cancel()
			mygo.RunOnMain(func() {
				if ctx.Err() != nil || busy || pollRevision != revision.Load() {
					return
				}
				if tunErr == nil {
					tunKnown = true
					if tun.IsChecked() != tunStatus.Enabled {
						tun.SetChecked(tunStatus.Enabled)
					}
					if !tun.IsEnabled() {
						tun.SetEnabled(true)
					}
				}
				if proxyErr == nil {
					applyProxyStatus(proxy)
				}
			})
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return menu
}

func requestCoreAction(ctx context.Context, client *http.Client, panel url.URL, token, action string) error {
	panel.Path = "/api/service/" + action
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, panel.String(), nil)
	if err != nil {
		return err
	}
	request.AddCookie(&http.Cookie{Name: desktopSessionCookie, Value: token})
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusOK {
		return nil
	}
	var result struct {
		Error string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&result) == nil && result.Error != "" {
		return fmt.Errorf("%s", result.Error)
	}
	return fmt.Errorf("本机管理器返回 HTTP %d", response.StatusCode)
}
