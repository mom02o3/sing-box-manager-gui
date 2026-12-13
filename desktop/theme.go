package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo"
)

type desktopTheme struct {
	path string
	mu   sync.Mutex
}

func (t *desktopTheme) GetMode() mygo.ThemeSource {
	t.mu.Lock()
	defer t.mu.Unlock()
	return mygo.Theme.Source()
}

func (t *desktopTheme) SetMode(mode mygo.ThemeSource) error {
	if !validThemeMode(mode) {
		return errors.New("无效的桌面主题")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := writeDesktopFile(t.path, string(mode)); err != nil {
		log.Printf("保存桌面主题失败: %v", err)
		return errors.New("保存桌面主题失败")
	}
	mygo.Theme.SetSource(mode)
	return nil
}

func validThemeMode(mode mygo.ThemeSource) bool {
	switch mode {
	case mygo.ThemeSystem, mygo.ThemeLight, mygo.ThemeDark:
		return true
	}
	return false
}

func readDesktopTheme(path string) mygo.ThemeSource {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("读取桌面主题失败: %v", err)
	}
	if mode := mygo.ThemeSource(strings.TrimSpace(string(data))); err == nil && validThemeMode(mode) {
		return mode
	}
	return mygo.ThemeSystem
}

// writeDesktopFile 原子地写入桌面偏好文件（主题、窗口关闭方式）。
func writeDesktopFile(path, value string) error {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(value + "\n")
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// desktopPreload 只向内置面板的来源暴露桌面绑定。
func desktopPreload(origin string) string {
	return fmt.Sprintf(`if (location.origin === %q) {
		window.sbmDesktopTheme = {
			getMode: () => window.mygo.call('DesktopTheme.GetMode'),
			setMode: (mode) => window.mygo.call('DesktopTheme.SetMode', mode)
		};
		window.sbmDesktopWindow = {
			getCloseAction: () => window.mygo.call('DesktopWindow.GetCloseAction'),
			setCloseAction: (action) => window.mygo.call('DesktopWindow.SetCloseAction', action)
		};
	}`, origin)
}
