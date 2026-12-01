package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

var remoteRuleSetClient = &http.Client{
	Timeout: 15 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("规则集下载重定向次数过多")
		}
		// 下载地址的路径与查询参数可能包含令牌。
		req.Header.Del("Referer")
		origin := via[0].URL
		if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
			req.Header.Del("Authorization")
		}
		return nil
	},
}

func RemoteRuleSetURL(value string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", fmt.Errorf("请输入有效的 HTTP 或 HTTPS 规则集地址")
	}
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String(), nil
}

// FetchRemoteRuleSet 仅下载并校验内容，调用方决定何时保存及应用。
func FetchRemoteRuleSet(ctx context.Context, sourceURL string) (storage.CustomRuleSetSource, error) {
	var empty storage.CustomRuleSetSource
	sourceURL, err := RemoteRuleSetURL(sourceURL)
	if err != nil {
		return empty, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return empty, fmt.Errorf("无法创建规则集下载请求")
	}
	req.Header.Set("Accept", "application/json")
	response, err := remoteRuleSetClient.Do(req)
	if err != nil {
		// 客户端错误可能包含完整 URL 及其下载令牌。
		return empty, fmt.Errorf("下载规则集失败，请检查地址和网络连接")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return empty, fmt.Errorf("下载规则集失败（HTTP %d）", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, storage.MaxCustomRuleSetBytes+1))
	if err != nil {
		return empty, fmt.Errorf("读取远程规则集失败")
	}
	return storage.ParseCustomRuleSetSource(raw)
}
