package main

import (
	"flag"
	"fmt"
	"log"
	"net/url"
	"strings"

	"github.com/egoist/mygo"
)

const appName = "SingBox Manager"

func main() {
	port := flag.Int("port", 9090, "本机 sbm 管理端口")
	flag.Parse()
	if *port < 1 || *port > 65535 {
		log.Fatal("管理端口必须在 1 到 65535 之间")
	}
	panel := url.URL{Scheme: "http", Host: fmt.Sprintf("127.0.0.1:%d", *port)}

	mygo.App.SetName(appName)
	mygo.App.WhenReady(func() { openPanel(panel) })
	mygo.App.OnWindowAllClosed(mygo.App.Quit)
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func openPanel(panel url.URL) {
	window := mygo.NewWindow(mygo.WindowOptions{
		Title:     appName,
		Width:     1200,
		Height:    800,
		MinWidth:  600,
		MinHeight: 480,
	})
	page := window.Page()
	loadPanel := func() {
		if err := page.LoadURL(panel.String()); err != nil {
			log.Print(err)
			window.Close()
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
				Detail:       "请确认 sbm 已启动并在 " + panel.String() + " 提供管理页面。",
				Buttons:      []string{"重试", "关闭"},
				CancelButton: 1,
			})
			if err == nil && result.Button == 0 {
				loadPanel()
				return
			}
			window.Close()
		}()
	})
	loadPanel()
}
