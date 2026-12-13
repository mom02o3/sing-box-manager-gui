package main

import (
	"errors"
	"log"
	"os"
	"strings"
	"sync"
)

// desktopCloseAction 决定托盘可用时关闭面板窗口做什么。
type desktopCloseAction string

const (
	// closeRelease 关闭面板并释放 webview 占用的内存，下次打开时重新加载页面。
	closeRelease desktopCloseAction = "release"
	// closeHide 只隐藏窗口，页面留在内存里，下次打开更快。
	closeHide desktopCloseAction = "hide"
)

func validCloseAction(action desktopCloseAction) bool {
	return action == closeRelease || action == closeHide
}

// desktopWindow 是页面设置窗口关闭方式的绑定。绑定方法在各自的 goroutine 中运行，
// 面板在主线程读取，所以用互斥锁保护。
type desktopWindow struct {
	path   string
	mu     sync.Mutex
	action desktopCloseAction
}

func (w *desktopWindow) GetCloseAction() desktopCloseAction {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.action == "" {
		return closeRelease
	}
	return w.action
}

func (w *desktopWindow) SetCloseAction(action desktopCloseAction) error {
	if !validCloseAction(action) {
		return errors.New("无效的窗口关闭方式")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := writeDesktopFile(w.path, string(action)); err != nil {
		log.Printf("保存窗口关闭方式失败: %v", err)
		return errors.New("保存窗口关闭方式失败")
	}
	w.action = action
	return nil
}

func readDesktopCloseAction(path string) desktopCloseAction {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("读取窗口关闭方式失败: %v", err)
	}
	if action := desktopCloseAction(strings.TrimSpace(string(data))); err == nil && validCloseAction(action) {
		return action
	}
	return closeRelease
}
