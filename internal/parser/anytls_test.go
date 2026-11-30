package parser

import (
	"encoding/base64"
	"reflect"
	"testing"
)

func TestAnyTLSSubscriptionLinks(t *testing.T) {
	const link = "anytls://p+ss%3A%40%2F%3D@[2001:db8::1]/?sni=edge.example.com&insecure=1&alpn=h2,http%2F1.1&fp=chrome#JP%20AnyTLS%2B"
	for name, content := range map[string]string{
		"plain":  link,
		"base64": base64.StdEncoding.EncodeToString([]byte(link)),
	} {
		t.Run(name, func(t *testing.T) {
			nodes, err := ParseSubscriptionContent(content)
			if err != nil || len(nodes) != 1 {
				t.Fatalf("parse: nodes=%d err=%v", len(nodes), err)
			}
			node := nodes[0]
			if node.Type != "anytls" || node.Tag != "JP AnyTLS+" || node.Server != "2001:db8::1" || node.ServerPort != 443 {
				t.Fatalf("unexpected node: %#v", node)
			}
			want := map[string]any{
				"password": "p+ss:@/=",
				"tls": map[string]any{
					"enabled":     true,
					"server_name": "edge.example.com",
					"insecure":    true,
					"alpn":        []string{"h2", "http/1.1"},
					"utls":        map[string]any{"enabled": true, "fingerprint": "chrome"},
				},
			}
			if !reflect.DeepEqual(node.Extra, want) {
				t.Fatalf("extra = %#v, want %#v", node.Extra, want)
			}
		})
	}
}

func TestAnyTLSLinkDefaults(t *testing.T) {
	node, err := ParseURL("anytls://secret@[2001:db8::1]:8443")
	if err != nil {
		t.Fatal(err)
	}
	if node.ServerPort != 8443 || node.Tag != "[2001:db8::1]:8443" {
		t.Fatalf("unexpected node: %#v", node)
	}
	want := map[string]any{"enabled": true, "server_name": "2001:db8::1"}
	if !reflect.DeepEqual(node.Extra["tls"], want) {
		t.Fatalf("tls = %#v, want %#v", node.Extra["tls"], want)
	}

	for _, link := range []string{
		"anytls://example.com",
		"anytls://secret@:443",
		"anytls://secret@example.com:",
		"anytls://secret@example.com:0",
		"anytls://secret@example.com:65536",
		"anytls://bad%zz@example.com",
	} {
		if _, err := ParseURL(link); err == nil {
			t.Errorf("accepted invalid link %q", link)
		}
	}
}

func TestAnyTLSClashSubscription(t *testing.T) {
	nodes, err := ParseSubscriptionContent(`proxies:
  - {name: SOCKS, type: socks5, server: example.com, port: 1080}
  - name: AnyTLS
    type: anytls
    server: example.com
    port: 8443
    password: secret
    sni: edge.example.com
    skip-cert-verify: true
    alpn: [h2]
    client-fingerprint: chrome
    idle-session-check-interval: 20
    idle-session-timeout: 45
    min-idle-session: 2
  - {name: Pinned, type: anytls, server: example.com, port: 443, password: secret, fingerprint: '00:AA', skip-cert-verify: true}
`)
	if err != nil || len(nodes) != 2 {
		t.Fatalf("parse: nodes=%d err=%v", len(nodes), err)
	}
	node := nodes[1]
	if nodes[0].Type != "socks" || node.Type != "anytls" || node.Tag != "AnyTLS" || node.Server != "example.com" || node.ServerPort != 8443 {
		t.Fatalf("unexpected nodes: %#v", nodes)
	}
	want := map[string]any{
		"password":                    "secret",
		"idle_session_check_interval": "20s",
		"idle_session_timeout":        "45s",
		"min_idle_session":            2,
		"tls": map[string]any{
			"enabled":     true,
			"server_name": "edge.example.com",
			"insecure":    true,
			"alpn":        []string{"h2"},
			"utls":        map[string]any{"enabled": true, "fingerprint": "chrome"},
		},
	}
	if !reflect.DeepEqual(node.Extra, want) {
		t.Fatalf("extra = %#v, want %#v", node.Extra, want)
	}
}
