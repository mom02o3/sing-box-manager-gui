package main

import (
	"flag"
	"log"
	"net/url"
	"os"
	"path/filepath"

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
	windowPrefs := &desktopWindow{}
	mygo.BindAs("DesktopWindow", windowPrefs)
	if os.Getenv("MYGO_GENERATE") != "" {
		return mygo.App.Run()
	}
	dataDir := flag.String("data", "", "桌面版数据目录")
	flag.Parse()
	mygo.App.SetName(appName)
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	panel := newDesktopPanel(windowPrefs)
	mygo.App.OnSecondInstance(func([]string, string) { panel.open("") })

	path, err := desktopDataDir(*dataDir)
	var manager *managerProcess
	if err == nil {
		theme.path = filepath.Join(path, "theme")
		mygo.Theme.SetSource(readDesktopTheme(theme.path))
		windowPrefs.path = filepath.Join(path, "close-action")
		windowPrefs.action = readDesktopCloseAction(windowPrefs.path)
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
			origin, ready, err := manager.waitReady()
			if err != nil {
				showStartupError(err)
				return
			}
			if err := setDesktopSessionCookie(origin, ready.Session); err != nil {
				showStartupError(err)
				return
			}
			initialPath := ""
			if ready.TunNeedsAuthorization {
				initialPath = "/settings"
			}
			mygo.RunOnMain(func() { panel.start(origin, ready.Session, initialPath) })
		}()
	})
	// 托盘可用时，面板关闭后应用继续在托盘运行；没有托盘就没有其他入口，直接退出。
	mygo.App.OnWindowAllClosed(func() {
		if !panel.tray {
			mygo.App.Quit()
		}
	})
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

func setDesktopSessionCookie(origin url.URL, token string) error {
	return mygo.Cookies.Set(mygo.Cookie{
		Name: desktopSessionCookie, Value: token, Domain: origin.Hostname(),
		HTTPOnly: true, SameSite: mygo.CookieSameSiteStrict,
	})
}

func showStartupError(err error) {
	log.Print(err)
	_, _ = mygo.Dialog.Message(mygo.MessageOptions{
		Title: appName, Type: mygo.MessageError, Message: "桌面管理器启动失败", Detail: err.Error(),
	})
	mygo.App.Quit()
}
