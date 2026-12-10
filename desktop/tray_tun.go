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

type desktopTunResult struct {
	Enabled bool   `json:"enabled"`
	Error   string `json:"error"`
}

var desktopTunClient = &http.Client{
	Timeout: 155 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func requestDesktopTun(ctx context.Context, panel url.URL, token string, enabled *bool) (desktopTunResult, error) {
	var result desktopTunResult
	panel.Path = "/api/desktop/tun"
	method := http.MethodGet
	var body io.Reader
	if enabled != nil {
		method = http.MethodPut
		body = strings.NewReader(`{"enabled":` + strconv.FormatBool(*enabled) + `}`)
	}
	request, err := http.NewRequestWithContext(ctx, method, panel.String(), body)
	if err != nil {
		return result, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(&http.Cookie{Name: desktopSessionCookie, Value: token})
	response, err := desktopTunClient.Do(request)
	if err != nil {
		return result, err
	}
	defer response.Body.Close()
	if err := json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&result); err != nil {
		return result, fmt.Errorf("无法读取本机 TUN 状态（HTTP %d）", response.StatusCode)
	}
	if response.StatusCode != http.StatusOK {
		if result.Error == "" {
			return result, fmt.Errorf("本机管理器返回 HTTP %d", response.StatusCode)
		}
		return result, fmt.Errorf("%s", result.Error)
	}
	return result, nil
}

func notifyDesktopTunChanged(ctx context.Context, window *mygo.Window, enabled bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, _ = window.Page().EvalContext(ctx, fmt.Sprintf(
		`window.dispatchEvent(new CustomEvent('sbm:desktop-tun-changed', {detail: %t}))`, enabled))
}

func showTunError(window *mygo.Window, err error) {
	_, _ = mygo.Dialog.Message(mygo.MessageOptions{
		Parent: window, Title: appName, Type: mygo.MessageWarning,
		Message: "切换 TUN 模式失败", Detail: err.Error(),
	})
}
