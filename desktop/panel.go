package main

import (
	"context"
	"errors"
	"log"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// desktopPanel 管理面板窗口。托盘可用时，关闭窗口默认销毁窗口和其中的 webview
// 来释放内存，应用只保留托盘；用户也可以在设置中改为只隐藏窗口，换取更快的打开速度。
// 从托盘或再次启动应用打开面板时，显示隐藏的窗口或重新创建窗口。
// 除 ctx 和 prefs 外的字段只在主线程访问，MyGo 在主线程调用各类监听器。
type desktopPanel struct {
	ctx      context.Context
	prefs    *desktopWindow
	origin   url.URL
	token    string
	ready    bool // 内置管理器已就绪，可以打开面板
	tray     bool // 托盘已创建
	window   *mygo.Window
	loadPath string // 当前窗口首次加载的路由，加载前托盘请求的路由会替换它
	loaded   bool   // 当前窗口已发出首次加载
	opens    uint64 // 打开请求的次数，关闭决策据此放弃期间被重新打开的窗口
	closing  bool   // 正在处理一次关闭请求（询问、保存或确认退出）
	quitting bool
}

func newDesktopPanel(prefs *desktopWindow) *desktopPanel {
	ctx, cancel := context.WithCancel(context.Background())
	p := &desktopPanel{ctx: ctx, prefs: prefs}
	mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { p.quitting = true })
	mygo.App.OnQuitCanceled(func() { p.quitting = false })
	mygo.App.OnQuit(cancel)
	return p
}

// start 在主线程调用：安装托盘并打开首个面板窗口。
func (p *desktopPanel) start(origin url.URL, token, initialPath string) {
	p.origin, p.token, p.ready = origin, token, true
	if err := installTray(p); err != nil {
		log.Printf("无法启用系统托盘: %v", err)
	} else {
		p.tray = true
	}
	p.open(initialPath)
}

// open 在主线程调用：显示已打开的面板并切换到 path，或者直接在 path 新建面板。
func (p *desktopPanel) open(path string) {
	if !p.ready || p.quitting {
		return
	}
	p.opens++
	if window := p.current(); window != nil {
		showWindow(window)
		switch {
		case path == "":
		case !p.loaded:
			// 窗口还在等待写入会话 Cookie，首次加载直接使用这个路由。
			p.loadPath = path
		default:
			go openPanelRoute(p.ctx, window, p.origin, path)
		}
		return
	}
	p.create(path)
}

// showWindow 在主线程调用。面板关闭或隐藏时 macOS 的 Dock 图标也被隐藏，显示前先恢复；
// 恢复时 MyGo 会激活应用，窗口因此显示在前台。其他平台忽略 Dock 调用。
func showWindow(window *mygo.Window) {
	restoreDock()
	if window.IsMinimized() {
		window.Restore()
	}
	window.Show()
}

func restoreDock() {
	if mygo.App.ActivationPolicy() != mygo.ActivationPolicyRegular {
		mygo.App.Dock.Show()
	}
}

// current 在主线程调用，返回已打开的面板窗口；面板关闭后为 nil。
func (p *desktopPanel) current() *mygo.Window {
	if p.window != nil && p.window.IsDestroyed() {
		p.window = nil
	}
	return p.window
}

// currentWindow 可在任意 goroutine 调用。
func (p *desktopPanel) currentWindow() *mygo.Window {
	var window *mygo.Window
	mygo.RunOnMain(func() { window = p.current() })
	return window
}

func (p *desktopPanel) create(path string) {
	// 首次启动时应用本来就是常规应用，restoreDock 不会重复激活。
	restoreDock()
	origin := p.origin.String()
	window := mygo.NewWindow(mygo.WindowOptions{
		Title:     appName,
		Width:     1200,
		Height:    800,
		MinWidth:  600,
		MinHeight: 480,
		// 重新创建的窗口回到用户上次关闭时的位置和大小。
		StateKey:        "panel",
		BackgroundColor: "light-dark(#f8fafc, #070709)",
		Page: mygo.PageOptions{
			TrustedOrigins: []string{origin},
			PreloadScript:  desktopPreload(origin) + scaleRepaintScript(),
		},
	})
	p.window = window
	window.OnClosed(func() {
		if p.window == window {
			p.window = nil
		}
		// 面板关闭后只保留托盘：macOS 同时移出 Dock 和应用切换器，其他平台忽略这一调用。
		if p.tray && !p.quitting {
			mygo.App.Dock.Hide()
		}
	})
	window.OnClose(func(event *mygo.CloseEvent) { p.requestClose(window, event) })

	page := window.Page()
	page.OnPageTitleUpdated(func(event *mygo.TitleEvent) {
		event.PreventDefault()
	})
	p.loadPath, p.loaded = path, false
	load := func() {
		if window.IsDestroyed() {
			return
		}
		target := p.origin
		target.Path = p.loadPath
		p.loaded = true
		if err := page.LoadURL(target.String()); err != nil {
			log.Print(err)
			mygo.App.Quit()
		}
	}
	page.OnWillNavigate(func(event *mygo.NavigateEvent) {
		// 现有日志和 CSV 导出使用同源的 blob URL。
		rawURL, isBlob := strings.CutPrefix(event.URL, "blob:")
		next, err := url.Parse(rawURL)
		if err == nil && next.Scheme == p.origin.Scheme && next.Host == p.origin.Host {
			return
		}
		event.PreventDefault()
		if err == nil && !isBlob && event.UserInitiated && (next.Scheme == "http" || next.Scheme == "https") {
			go mygo.Shell.OpenExternal(event.URL)
		}
	})
	page.OnDidFailLoad(func(failure *mygo.LoadError) {
		log.Print(failure)
		if window.IsDestroyed() {
			return
		}
		tray := p.tray
		go func() {
			result, err := mygo.Dialog.Message(mygo.MessageOptions{
				Parent:       window,
				Type:         mygo.MessageError,
				Title:        appName,
				Message:      "无法打开本机 sbm 面板",
				Detail:       "无法连接内置管理器，请重试或重新打开桌面应用。",
				Buttons:      []string{"重试", "关闭"},
				CancelButton: 1,
			})
			if window.IsDestroyed() {
				return
			}
			if err == nil && result.Button == 0 {
				mygo.RunOnMain(load)
				return
			}
			// 托盘可用时只关闭面板，内核继续运行，用户可以稍后从托盘重试；否则退出应用。
			if tray {
				mygo.RunOnMain(window.Destroy)
				return
			}
			mygo.App.Quit()
		}()
	})

	// WebView2 的会话 Cookie 随最后一个 webview 一起消失，每个新窗口加载前都重新写入。
	// 写入失败时面板的接口都会被拒绝，不加载页面，提示后关闭面板。
	panelURL, token := p.origin, p.token
	go func() {
		if err := setDesktopSessionCookie(panelURL, token); err != nil {
			log.Printf("写入桌面会话失败: %v", err)
			_, _ = mygo.Dialog.Message(mygo.MessageOptions{
				Parent: window, Type: mygo.MessageError, Title: appName,
				Message: "无法打开本机 sbm 面板",
				Detail:  "无法建立桌面会话：" + err.Error() + "\n请稍后从托盘重新打开面板。",
			})
			mygo.RunOnMain(window.Destroy)
			return
		}
		mygo.RunOnMain(load)
	}()
}

// closeResult 是一次关闭请求的结果。
type closeResult int

const (
	keepPanel    closeResult = iota // 用户取消、保存失败，或托盘不可用时选择不退出
	hidePanel                       // 只隐藏窗口，页面留在内存里
	releasePanel                    // 销毁窗口，释放 webview
)

// requestClose 处理用户关闭面板：托盘可用时按设置隐藏或销毁窗口，否则询问是否退出应用。
// 退出应用时窗口直接关闭。
func (p *desktopPanel) requestClose(window *mygo.Window, event *mygo.CloseEvent) {
	if p.quitting {
		return
	}
	event.PreventDefault()
	if p.closing {
		return
	}
	p.closing = true
	tray, hide := p.tray, p.prefs.GetCloseAction() == closeHide
	opens := p.opens
	go func() {
		result := p.confirmClose(window, tray, hide)
		mygo.RunOnMain(func() {
			p.closing = false
			// 决策期间用户又从托盘或再次启动应用打开了面板：以后一次请求为准。
			if p.quitting || window.IsDestroyed() || p.opens != opens {
				return
			}
			switch result {
			case hidePanel:
				window.Hide()
				// 只保留托盘：macOS 同时移出 Dock 和应用切换器，其他平台忽略这一调用。
				mygo.App.Dock.Hide()
			case releasePanel:
				window.Destroy() // OnClosed 隐藏 Dock 图标
			}
		})
	}()
}

// confirmClose 在后台 goroutine 运行，决定如何处理这次关闭。托盘不可用而用户确认退出时，
// 它直接退出应用。
func (p *desktopPanel) confirmClose(window *mygo.Window, tray, hide bool) closeResult {
	visible := tray && trayHostAvailable(p.ctx)
	// 隐藏的页面留在内存里，未保存的编辑不会丢失，不必询问。
	if visible && hide {
		return hidePanel
	}
	if !resolveUnsavedChanges(p.ctx, window) {
		return keepPanel
	}
	if visible {
		return releasePanel
	}
	if confirmQuitWithoutTray(window) {
		mygo.App.Quit()
	}
	return keepPanel
}

// showError 在主线程调用。面板已打开时对话框附在面板上；面板关闭时直接显示对话框，
// 不为显示错误重新创建面板。
func (p *desktopPanel) showError(options mygo.MessageOptions) {
	if window := p.current(); window != nil {
		showWindow(window)
		options.Parent = window
	}
	go mygo.Dialog.Message(options)
}

// trayHostAvailable 报告托盘图标此刻能否被用户看到和点击。
func trayHostAvailable(ctx context.Context) bool {
	if runtime.GOOS != "linux" {
		return true
	}
	return linuxTrayHostAvailable(ctx)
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

// 页面通过 window.sbmUnsavedChanges 报告未保存的编辑，见 web/src/utils/unsavedChanges.ts。
const (
	unsavedChangesPending = `window.sbmUnsavedChanges ? window.sbmUnsavedChanges.pending() : []`
	unsavedChangesSave    = `window.sbmUnsavedChanges ? window.sbmUnsavedChanges.save() : true`
)

// resolveUnsavedChanges 在后台 goroutine 运行。页面有未保存的设置时询问用户保存、丢弃
// 还是取消，返回能否继续关闭窗口。页面没有响应时不阻止关闭。
func resolveUnsavedChanges(ctx context.Context, window *mygo.Window) bool {
	pending := pendingUnsavedChanges(ctx, window)
	if len(pending) == 0 {
		return true
	}
	const (
		saveButton    = 0
		discardButton = 1
		cancelButton  = 2
	)
	result, err := mygo.Dialog.Message(mygo.MessageOptions{
		Parent: window, Type: mygo.MessageWarning, Title: appName,
		Message: "关闭窗口前要保存修改吗？",
		Detail:  "以下修改尚未保存：\n" + strings.Join(pending, "\n") + "\n\n丢弃后这些修改不会生效。",
		Buttons: []string{"保存", "丢弃", "取消"}, DefaultButton: saveButton, CancelButton: cancelButton,
	})
	if err != nil {
		log.Printf("无法询问未保存的设置: %v", err)
		return false
	}
	switch result.Button {
	case saveButton:
		return saveUnsavedChanges(ctx, window)
	case discardButton:
		return true
	}
	return false
}

func pendingUnsavedChanges(ctx context.Context, window *mygo.Window) []string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	value, err := window.Page().EvalContext(ctx, unsavedChangesPending)
	if err != nil {
		log.Printf("无法读取页面的未保存修改: %v", err)
		return nil
	}
	items, _ := value.([]any)
	var pending []string
	for _, item := range items {
		if text, ok := item.(string); ok && text != "" {
			pending = append(pending, text)
		}
	}
	return pending
}

// saveUnsavedChanges 调用页面自己的保存逻辑。保存失败时页面会显示原因，窗口保持打开。
func saveUnsavedChanges(ctx context.Context, window *mygo.Window) bool {
	// 设置接口的请求超时为 30 秒，这里多留一些余量。
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	value, err := window.Page().EvalContext(ctx, unsavedChangesSave)
	if err == nil {
		saved, _ := value.(bool)
		return saved
	}
	log.Printf("保存未保存的设置失败: %v", err)
	if !window.IsDestroyed() {
		detail := err.Error()
		if errors.Is(err, context.DeadlineExceeded) {
			detail = "页面在 45 秒内没有完成保存。"
		}
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{
			Parent: window, Type: mygo.MessageError, Title: appName,
			Message: "保存设置失败，窗口保持打开", Detail: detail,
		})
	}
	return false
}
