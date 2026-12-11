package main

import (
	"flag"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
)

const (
	appName              = "SingBox Manager"
	desktopDataFolder    = "singbox-manager-desktop"
	desktopSessionCookie = "sbm_desktop_session"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	theme := &desktopTheme{}
	mygo.BindAs("DesktopTheme", theme)
	if os.Getenv("MYGO_GENERATE") != "" {
		return mygo.App.Run()
	}
	dataDir := flag.String("data", "", "桌面版数据目录")
	flag.Parse()
	mygo.App.SetName(appName)
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	mygo.App.OnSecondInstance(func([]string, string) {
		for _, window := range mygo.Windows() {
			showPanel(window)
		}
	})

	path, err := desktopDataDir(*dataDir)
	var manager *managerProcess
	if err == nil {
		theme.path = filepath.Join(path, "theme")
		mygo.Theme.SetSource(readDesktopTheme(theme.path))
		manager, err = startManager(path)
	}
	if manager != nil {
		defer manager.stop()
	}
	mygo.App.WhenReady(func() {
		go func() {
			if err != nil {
				showStartupError(err)
				return
			}
			panel, ready, err := manager.waitReady()
			if err != nil {
				showStartupError(err)
				return
			}
			if err := mygo.Cookies.Set(mygo.Cookie{
				Name: desktopSessionCookie, Value: ready.Session, Domain: panel.Hostname(),
				HTTPOnly: true, SameSite: mygo.CookieSameSiteStrict,
			}); err != nil {
				showStartupError(err)
				return
			}
			initialPath := ""
			if ready.TunNeedsAuthorization {
				initialPath = "/settings"
			}
			openPanel(panel, ready.Session, initialPath)
		}()
	})
	mygo.App.OnWindowAllClosed(mygo.App.Quit)
	return mygo.App.Run()
}

func desktopDataDir(override string) (string, error) {
	if override != "" {
		return filepath.Abs(override)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, desktopDataFolder), nil
}

func showStartupError(err error) {
	log.Print(err)
	_, _ = mygo.Dialog.Message(mygo.MessageOptions{
		Title: appName, Type: mygo.MessageError, Message: "桌面管理器启动失败", Detail: err.Error(),
	})
	mygo.App.Quit()
}

func openPanel(panel url.URL, token, initialPath string) {
	window := mygo.NewWindow(mygo.WindowOptions{
		Title:           appName,
		Width:           1200,
		Height:          800,
		MinWidth:        600,
		MinHeight:       480,
		BackgroundColor: "light-dark(#f8fafc, #070709)",
		Page: mygo.PageOptions{
			TrustedOrigins: []string{panel.String()},
			PreloadScript:  desktopThemePreload(panel.String()),
		},
	})
	page := window.Page()
	page.OnPageTitleUpdated(func(event *mygo.TitleEvent) {
		event.PreventDefault()
	})
	loadPanel := func() {
		target := panel
		target.Path = initialPath
		if err := page.LoadURL(target.String()); err != nil {
			log.Print(err)
			mygo.App.Quit()
		}
	}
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
	page.OnDidFailLoad(func(failure *mygo.LoadError) {
		log.Print(failure)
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
			if err == nil && result.Button == 0 {
				loadPanel()
				return
			}
			mygo.App.Quit()
		}()
	})
	if err := installTray(window, panel, token); err != nil {
		log.Printf("无法启用系统托盘: %v", err)
	}
	loadPanel()
}

func showPanel(window *mygo.Window) {
	if window.IsMinimized() {
		window.Restore()
	}
	window.Show()
}
