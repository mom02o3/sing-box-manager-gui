package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// desktopTunResult 与 /api/desktop/tun 的响应保持一致；旧字段缺失时按可用处理。
type desktopTunResult struct {
	Enabled      bool `json:"enabled"`
	Available    bool `json:"available"`
	CanAuthorize bool `json:"can_authorize"`
}

var desktopTunClient = &http.Client{
	Timeout: 155 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func requestDesktopTun(ctx context.Context, panel url.URL, token string, enabled *bool) (desktopTunResult, error) {
	var result desktopTunResult
	err := requestDesktopControl(ctx, desktopTunClient, panel, token, "/api/desktop/tun", enabled, &result)
	return result, err
}

type desktopSystemProxyResult struct {
	Enabled        bool   `json:"enabled"`
	Available      bool   `json:"available"`
	Address        string `json:"address"`
	RestorePending bool   `json:"restore_pending"`
}

func requestDesktopSystemProxy(ctx context.Context, client *http.Client, panel url.URL, token string, enabled *bool) (desktopSystemProxyResult, error) {
	var result desktopSystemProxyResult
	err := requestDesktopControl(ctx, client, panel, token, "/api/desktop/system-proxy", enabled, &result)
	return result, err
}

func requestDesktopControl(ctx context.Context, client *http.Client, panel url.URL, token, path string, enabled *bool, result any) error {
	panel.Path = path
	method := http.MethodGet
	var body io.Reader
	if enabled != nil {
		method = http.MethodPut
		body = strings.NewReader(`{"enabled":` + strconv.FormatBool(*enabled) + `}`)
	}
	request, err := http.NewRequestWithContext(ctx, method, panel.String(), body)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: desktopSessionCookie, Value: token})
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	decoder := json.NewDecoder(io.LimitReader(response.Body, 8192))
	if response.StatusCode != http.StatusOK {
		var result struct {
			Error string `json:"error"`
		}
		if decoder.Decode(&result) == nil && result.Error != "" {
			return fmt.Errorf("%s", result.Error)
		}
		return fmt.Errorf("本机管理器返回 HTTP %d", response.StatusCode)
	}
	if err := decoder.Decode(result); err != nil {
		return fmt.Errorf("无法读取本机管理器的状态: %w", err)
	}
	return nil
}

// notifyDesktopTunChanged 让打开的设置页同步托盘的切换；面板关闭时下次打开会重新读取。
func notifyDesktopTunChanged(ctx context.Context, window *mygo.Window, enabled bool) {
	if window == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, _ = window.Page().EvalContext(ctx, fmt.Sprintf(
		`window.dispatchEvent(new CustomEvent('sbm:desktop-tun-changed', {detail: %t}))`, enabled))
}

func tunErrorMessage(err error) mygo.MessageOptions {
	return mygo.MessageOptions{
		Title: appName, Type: mygo.MessageWarning,
		Message: "切换 TUN 模式失败", Detail: err.Error(),
	}
}
