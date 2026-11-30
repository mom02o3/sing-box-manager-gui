package parser

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

type AnyTLSParser struct{}

func (p *AnyTLSParser) Protocol() string {
	return "anytls"
}

func (p *AnyTLSParser) Parse(rawURL string) (*storage.Node, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("无效的 AnyTLS 链接")
	}

	password := u.User.Username()
	if password == "" {
		return nil, fmt.Errorf("AnyTLS 节点缺少密码")
	}
	if suffix, ok := u.User.Password(); ok {
		password += ":" + suffix
	}

	portString := u.Port()
	if portString == "" {
		portString = "443"
	}
	port, err := strconv.Atoi(portString)
	if err != nil || port < 1 || port > 65535 || strings.HasSuffix(u.Host, ":") {
		return nil, fmt.Errorf("无效的 AnyTLS 端口")
	}
	server := u.Hostname()
	name := u.Fragment
	if name == "" {
		name = net.JoinHostPort(server, strconv.Itoa(port))
	}

	params, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("无效的 AnyTLS 链接参数")
	}
	tls := map[string]any{
		"enabled":     true,
		"server_name": getParamString(params, "sni", server),
	}
	if getParamBool(params, "insecure") || (!params.Has("insecure") && getParamBool(params, "allowInsecure")) {
		tls["insecure"] = true
	}
	if alpn := params.Get("alpn"); alpn != "" {
		tls["alpn"] = strings.Split(alpn, ",")
	}
	if fingerprint := params.Get("fp"); fingerprint != "" {
		tls["utls"] = map[string]any{"enabled": true, "fingerprint": fingerprint}
	}

	return &storage.Node{
		Tag:        name,
		Type:       p.Protocol(),
		Server:     server,
		ServerPort: port,
		Extra:      map[string]any{"password": password, "tls": tls},
	}, nil
}
