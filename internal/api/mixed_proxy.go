package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"

	"github.com/xiaobei/singbox-manager/internal/builder"
)

var errNoAppliedMixedConfig = errors.New("请先应用 sing-box 配置")

type appliedMixedInbound struct {
	builder.Inbound
	Users []json.RawMessage `json:"users"`
	TLS   struct {
		Enabled bool `json:"enabled"`
	} `json:"tls"`
}

func (s *Server) appliedMixedInbound() (appliedMixedInbound, error) {
	// Read the deployed inbound, since the saved draft can use a different port.
	raw, exists, err := s.readAppliedConfig()
	if err != nil {
		return appliedMixedInbound{}, fmt.Errorf("读取已应用配置失败: %w", err)
	}
	if !exists {
		return appliedMixedInbound{}, errNoAppliedMixedConfig
	}
	var config struct {
		Inbounds []appliedMixedInbound `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return appliedMixedInbound{}, fmt.Errorf("解析已应用配置失败: %w", err)
	}
	for _, inbound := range config.Inbounds {
		if inbound.Tag == "mixed-in" && inbound.Type == "mixed" && inbound.ListenPort >= 1 && inbound.ListenPort <= 65535 {
			return inbound, nil
		}
	}
	return appliedMixedInbound{}, fmt.Errorf("已应用配置中缺少可用的 mixed-in 代理入站")
}

func (inbound appliedMixedInbound) proxyURL() *url.URL {
	host := inbound.Listen
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return &url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(inbound.ListenPort))}
}
