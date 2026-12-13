package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// Dispatch the same cancelable event used by the web panel's edited forms.
// Window.Destroy/Close at the native layer does not run browser beforeunload.
const panelDirty = `!window.dispatchEvent(new Event('beforeunload', { cancelable: true }))`
const panelCloseStatus = `!window.dispatchEvent(new Event('sbm:panel-saving', { cancelable: true })) ? 'saving' : (` + panelDirty + ` ? 'dirty' : 'clean')`

func runPanel(input io.Reader) (int, error) {
	decoder := json.NewDecoder(input)
	var start panelStart
	if err := decoder.Decode(&start); err != nil {
		return 0, fmt.Errorf("未收到面板启动参数")
	}
	panel, err := url.Parse(start.URL)
	if err != nil || panel.Scheme != "http" || panel.Hostname() != "127.0.0.1" || panel.Port() == "" || panel.User != nil || start.Token == "" || !validPanelRoute(start.Route) {
		return 0, fmt.Errorf("面板启动参数无效")
	}
	mygo.App.SetName(appName)
	mygo.BindAs("DesktopTheme", &desktopTheme{path: start.ThemePath})
	mygo.Theme.SetSource(readDesktopTheme(start.ThemePath))
	var exitCode int
	var startupErr error
	mygo.App.WhenReady(func() {
		go func() {
			err := mygo.Cookies.Set(mygo.Cookie{
				Name: desktopSessionCookie, Value: start.Token, Domain: panel.Hostname(),
				HTTPOnly: true, SameSite: mygo.CookieSameSiteStrict,
			})
			mygo.RunOnMain(func() {
				if err != nil {
					startupErr = fmt.Errorf("无法初始化面板会话")
					mygo.App.Quit()
					return
				}
				openPanel(*panel, start, decoder, &exitCode)
			})
		}()
	})
	if err := mygo.App.Run(); err != nil {
		return 0, err
	}
	return exitCode, startupErr
}

func validPanelRoute(path string) bool {
	switch path {
	case "", "/settings", "/proxies", "/logs":
		return true
	}
	return false
}

func openPanel(panel url.URL, start panelStart, input *json.Decoder, exitCode *int) {
	window := mygo.NewWindow(mygo.WindowOptions{
		Title: appName, Width: 1200, Height: 800, MinWidth: 600, MinHeight: 480,
		BackgroundColor: "light-dark(#f8fafc, #070709)",
		Page: mygo.PageOptions{
			TrustedOrigins: []string{panel.String()},
			PreloadScript:  desktopThemePreload(panel.String()),
		},
	})
	page := window.Page()
	ctx, cancel := context.WithCancel(context.Background())
	var closing, closed, appQuit bool // main thread only
	finish := func(quitApp bool) {
		if closed {
			return
		}
		closed = true
		if quitApp {
			*exitCode = panelExitQuit
		}
		mygo.App.Quit()
	}
	// 窗口被直接销毁时面板进程不能残留。
	window.OnClosed(func() {
		cancel()
		finish(false)
	})
	requestClose := func(quitApp bool) {
		if closed {
			return
		}
		appQuit = appQuit || quitApp
		if closing {
			return
		}
		closing = true
		go func() {
			needsQuit := !quitApp && (!start.TrayCreated || runtime.GOOS == "linux" && !linuxTrayHostAvailable(ctx))
			check, done := context.WithTimeout(ctx, 2*time.Second)
			status, _ := page.EvalContext(check, panelCloseStatus)
			done()
			proceed := false
			if ctx.Err() == nil {
				switch status {
				case "clean":
					proceed = true
				case "saving":
					_, _ = mygo.Dialog.Message(mygo.MessageOptions{
						Parent: window, Type: mygo.MessageInfo, Title: "正在保存",
						Message: "请等当前操作完成后再关闭面板。",
					})
				default: // A failed check must not silently discard a draft.
					proceed = confirmDiscardPanel(window)
				}
			}
			if proceed && needsQuit && ctx.Err() == nil {
				quitApp = confirmQuitWithoutTray(window)
				proceed = quitApp
			}
			mygo.RunOnMain(func() {
				closing = false
				if !proceed || ctx.Err() != nil {
					if appQuit && ctx.Err() == nil {
						// 用户选择继续编辑：托盘进程不再等待这次退出。
						fmt.Fprintln(os.Stdout, panelQuitDeclined)
					}
					appQuit = false
					return
				}
				finish(appQuit || quitApp)
			})
		}()
	}
	window.OnClose(func(event *mygo.CloseEvent) {
		if !closed {
			event.PreventDefault()
			requestClose(false)
		}
	})
	mygo.App.OnBeforeQuit(func(event *mygo.QuitEvent) {
		if closed {
			return
		}
		if event.SessionEnding {
			closed = true
			return
		}
		event.PreventDefault()
		if appQuit {
			requestClose(true)
		} else {
			// 信号等应用级退出只结束面板进程，代理内核和管理器继续运行。
			finish(false)
		}
	})
	page.OnPageTitleUpdated(func(event *mygo.TitleEvent) { event.PreventDefault() })
	page.OnWillNavigate(func(event *mygo.NavigateEvent) {
		// 现有日志和 CSV 导出使用同源的 blob URL。
		rawURL, isBlob := strings.CutPrefix(event.URL, "blob:")
		target, err := url.Parse(rawURL)
		if err == nil && target.Scheme == panel.Scheme && target.Host == panel.Host {
			return
		}
		event.PreventDefault()
		if err == nil && !isBlob && event.UserInitiated && (target.Scheme == "http" || target.Scheme == "https") {
			go mygo.Shell.OpenExternal(event.URL)
		}
	})
	load := func(path string) {
		target := panel
		target.Path = path
		if err := page.LoadURL(target.String()); err != nil {
			log.Print(err)
		}
	}
	page.OnDidFailLoad(func(failure *mygo.LoadError) {
		log.Print(failure)
		if closing || closed {
			return
		}
		go func() {
			result, err := mygo.Dialog.Message(mygo.MessageOptions{
				Parent: window, Type: mygo.MessageError, Title: appName,
				Message: "无法打开本机 sbm 面板", Detail: "无法连接内置管理器。",
				Buttons: []string{"重试", "关闭面板"}, CancelButton: 1,
			})
			mygo.RunOnMain(func() {
				if closed || closing || window.IsDestroyed() {
					return
				}
				if err == nil && result.Button == 0 {
					load(start.Route)
				} else {
					requestClose(false)
				}
			})
		}()
	})
	load(start.Route)
	go func() {
		for {
			var command panelCommand
			if input.Decode(&command) != nil {
				// The tray process has exited or closed its control pipe.
				mygo.RunOnMain(func() { finish(false) })
				return
			}
			mygo.RunOnMain(func() {
				if closed {
					return
				}
				switch command.Action {
				case "open":
					if closing {
						return
					}
					if window.IsMinimized() {
						window.Restore()
					}
					window.Show()
					if command.Route != "" && validPanelRoute(command.Route) {
						go navigatePanel(ctx, window, command.Route, func() {
							if !closing && !closed {
								load(command.Route)
							}
						})
					}
				case "tun":
					go notifyDesktopTunChanged(ctx, window, command.Enabled)
				case "quit":
					requestClose(true)
				}
			})
		}
	}()
}

func navigatePanel(ctx context.Context, window *mygo.Window, route string, fallback func()) {
	navigation, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Do not leave an editor with unsaved changes on a tray shortcut.
	code := fmt.Sprintf(`(%s) || !window.dispatchEvent(new CustomEvent('sbm:desktop-navigate', { detail: %s, cancelable: true }))`, panelDirty, strconv.Quote(route))
	if handled, err := window.Page().EvalContext(navigation, code); err == nil && handled == false {
		mygo.RunOnMain(fallback)
	}
}

func confirmDiscardPanel(window *mygo.Window) bool {
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent: window, Type: mygo.MessageWarning, Title: "关闭面板",
		Message: "面板可能有未保存的编辑。",
		Detail:  "返回编辑页面保存，或放弃这些修改并关闭面板。",
		Buttons: []string{"返回保存", "丢弃并关闭"}, DefaultButton: 0, CancelButton: 0, DestructiveButtons: []int{1},
	})
	return err == nil && result.Button == 1
}
