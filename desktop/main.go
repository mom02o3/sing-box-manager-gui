package main

import (
	"flag"
	"log"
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
	if len(os.Args) == 2 && os.Args[1] == "--internal-panel" {
		code, err := runPanel(os.Stdin)
		if err != nil {
			log.Fatal(err)
		}
		os.Exit(code)
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if os.Getenv("MYGO_GENERATE") != "" {
		mygo.BindAs("DesktopTheme", &desktopTheme{})
		return mygo.App.Run()
	}
	dataDir := flag.String("data", "", "桌面版数据目录")
	flag.Parse()
	mygo.App.SetName(appName)
	if !mygo.App.RequestSingleInstanceLock() {
		return nil
	}
	host := &panelHost{}
	mygo.App.OnSecondInstance(func([]string, string) { host.open("") })
	mygo.App.OnActivate(func(visible bool) {
		if !visible {
			host.open("")
		}
	})
	mygo.App.OnBeforeQuit(host.beforeQuit)

	path, err := desktopDataDir(*dataDir)
	var manager *managerProcess
	if err == nil {
		manager, err = startManager(path)
	}
	if manager != nil {
		defer manager.stop()
		// Stop the panel before stopping the manager it is using.
		defer host.stop()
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
			mygo.RunOnMain(func() {
				if host.stopping {
					return
				}
				host.start = panelStart{URL: panel.String(), Token: ready.Session, ThemePath: filepath.Join(path, "theme")}
				host.start.TrayCreated = installTray(host, panel, ready.Session)
				initialPath := ""
				if ready.TunNeedsAuthorization {
					initialPath = "/settings"
				}
				host.open(initialPath)
			})
		}()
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

func showStartupError(err error) {
	log.Print(err)
	_, _ = mygo.Dialog.Message(mygo.MessageOptions{
		Title: appName, Type: mygo.MessageError, Message: "桌面管理器启动失败", Detail: err.Error(),
	})
	mygo.App.Quit()
}
