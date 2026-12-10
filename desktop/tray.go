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
	"strconv"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
)

//go:embed resources/icon.png
var trayIcon []byte

func installTray(window *mygo.Window, panel url.URL, token string) error {
	ctx, cancel := context.WithCancel(context.Background())
	menu := newTrayMenu(ctx, window, panel, token)
	options := mygo.TrayOptions{ID: "sbm-gui", Icon: trayIcon, ToolTip: appName}
	// Linux panels render the StatusNotifierItem menu themselves.
	if runtime.GOOS == "linux" {
		options.Menu = menu
	}
	tray, err := mygo.NewTray(options)
	if err != nil {
		cancel()
		return err
	}
	tray.OnClick(func() { showPanel(window) })
	if runtime.GOOS != "linux" {
		tray.OnRightClick(func() {
			tray.SetMenu(menu)
			tray.PopUpMenu()
			tray.SetMenu(nil)
		})
		var quitting bool // MyGo calls these listeners on the main thread.
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { quitting = true })
		mygo.App.OnQuitCanceled(func() { quitting = false })
		window.OnClose(func(event *mygo.CloseEvent) {
			if !quitting {
				event.PreventDefault()
				window.Hide()
			}
		})
	}
	mygo.App.OnActivate(func(visible bool) {
		if !visible {
			showPanel(window)
		}
	})
	mygo.App.OnQuit(cancel)
	return nil
}

func newTrayMenu(ctx context.Context, window *mygo.Window, panel url.URL, token string) *mygo.Menu {
	open := func(path string) func(*mygo.MenuItem, *mygo.Window) {
		return func(*mygo.MenuItem, *mygo.Window) {
			showPanel(window)
			if path != "" {
				go openPanelRoute(ctx, window, panel, path)
			}
		}
	}
	items := []*mygo.MenuItem{
		{ID: "open", Label: "打开面板", Click: open("")},
		{ID: "proxies", Label: "代理", Click: open("/proxies")},
		{ID: "logs", Label: "实时日志", Click: open("/logs")},
		mygo.Separator(),
	}
	var controls []*mygo.MenuItem
	var busy bool // Accessed only on the main thread.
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
			busy = true
			for _, item := range controls {
				item.SetEnabled(false)
			}
			go func() {
				err := requestCoreAction(ctx, client, panel, token, action.id)
				mygo.RunOnMain(func() {
					busy = false
					for _, item := range controls {
						item.SetEnabled(true)
					}
					if err != nil && ctx.Err() == nil && !window.IsDestroyed() {
						showPanel(window)
						go mygo.Dialog.Message(mygo.MessageOptions{
							Parent: window, Type: mygo.MessageError, Title: appName,
							Message: action.label + "失败", Detail: err.Error(),
						})
					}
				})
			}()
		}})
	}
	var tunRevision atomic.Uint64
	tun := &mygo.MenuItem{
		ID: "tun", Label: "TUN 模式", Type: mygo.MenuItemCheckbox, Disabled: true,
		Click: func(item *mygo.MenuItem, _ *mygo.Window) {
			enabled := item.IsChecked()
			if busy {
				item.SetChecked(!enabled)
				return
			}
			tunRevision.Add(1)
			busy = true
			for _, control := range controls {
				control.SetEnabled(false)
			}
			go func() {
				result, err := requestDesktopTun(ctx, panel, token, &enabled)
				if err == nil {
					notifyDesktopTunChanged(ctx, window, result.Enabled)
				}
				mygo.RunOnMain(func() {
					busy = false
					for _, control := range controls {
						control.SetEnabled(true)
					}
					if err == nil {
						item.SetChecked(result.Enabled)
						return
					}
					item.SetChecked(!enabled)
					if ctx.Err() == nil && !window.IsDestroyed() {
						showPanel(window)
						go showTunError(window, err)
					}
				})
			}()
		},
	}
	controls = append([]*mygo.MenuItem{tun}, controls...)
	items = append(items, controls...)
	items = append(items, mygo.Separator(), &mygo.MenuItem{ID: "quit", Label: "退出应用", Role: mygo.RoleQuit})
	menu := mygo.NewMenu(items)
	go func() {
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			revision := tunRevision.Load()
			statusCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			result, err := requestDesktopTun(statusCtx, panel, token, nil)
			cancel()
			if err == nil {
				mygo.RunOnMain(func() {
					if !busy && revision == tunRevision.Load() {
						if tun.IsChecked() != result.Enabled {
							tun.SetChecked(result.Enabled)
						}
						if !tun.IsEnabled() {
							tun.SetEnabled(true)
						}
					}
				})
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return menu
}

func openPanelRoute(ctx context.Context, window *mygo.Window, panel url.URL, path string) {
	navigation, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Keep the existing React page alive so route changes retain the log buffer.
	code := fmt.Sprintf(`!window.dispatchEvent(new CustomEvent('sbm:desktop-navigate', { detail: %s, cancelable: true }))`, strconv.Quote(path))
	if handled, err := window.Page().EvalContext(navigation, code); err == nil && handled == true {
		return
	}
	if ctx.Err() == nil && !window.IsDestroyed() {
		panel.Path = path
		if err := window.Page().LoadURL(panel.String()); err != nil {
			log.Print(err)
		}
	}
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
