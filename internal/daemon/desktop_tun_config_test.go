package daemon

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/builder"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestElevatedTunConfigAcceptsGeneratedDesktopConfig(t *testing.T) {
	settings := storage.DefaultSettings()
	settings.TunEnabled = true
	settings.ClashAPISecret = "fixture"
	config, err := builder.NewConfigBuilder(settings, nil, nil, nil, nil).
		WithPlatform("windows").WithWindowsDesktopTun().WithSingBoxVersion("sing-box version 1.14.1").Build()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := elevatedTunConfig(raw); err != nil {
		t.Fatal(err)
	}
}

func TestElevatedTunConfigAcceptsManagedProxyFields(t *testing.T) {
	raw := []byte(`{
		"inbounds":[{"type":"mixed"},{"type":"tun"}],
		"dns":{"servers":[{"type":"https","path":"/dns-query"},{"type":"hosts","predefined":{"Path":["192.0.2.1"]}}]},
		"outbounds":[{"type":"vless","transport":{"type":"ws","path":"/proxy","headers":{"Path":["value"]}}}],
		"route":{"rules":[{"process_path":["/Applications/App"]}]},
		"experimental":{"cache_file":{"enabled":true,"path":"cache.db"},"clash_api":{"external_controller":"127.0.0.1:9090","secret":"fixture"}}
	}`)
	config, err := elevatedTunConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(config) || !configHasTun(config) || !bytes.Contains(config, []byte(`"/dns-query"`)) {
		t.Fatalf("unexpected staged config: %s", config)
	}
}

func TestElevatedTunConfigRejectsPrivilegedFileAndProcessOptions(t *testing.T) {
	for _, tc := range []struct{ options, field string }{
		{`"log":{"output":"custom.log"}`, "log.output"},
		{`"experimental":{"cache_file":{"path":"../elsewhere.db"}}`, "cache_file.path"},
		{`"experimental":{"clash_api":{"external_ui":"example"}}`, "clash_api.external_ui"},
		{`"experimental":{"clash_api":{"external_controller":"0.0.0.0:9090","secret":"fixture"}}`, "clash_api.external_controller"},
		{`"dns":{"servers":[{"type":"hosts","path":["hosts"]}]}`, "dns.servers.path"},
		{`"outbounds":[{"type":"direct","tls":{"Certificate_Path":"test.pem"}}]`, "certificate_path"},
		{`"outbounds":[{"type":"tor"}]`, "outbounds.type"},
		{`"services":[{"type":"resolved"}]`, "services"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			raw := []byte(`{"inbounds":[{"type":"tun"}],` + tc.options + `}`)
			_, err := elevatedTunConfig(raw)
			if err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("got %v, want rejection of %s", err, tc.field)
			}
		})
	}
}

func TestElevatedTunConfigStagesOnlyValidatedJSON(t *testing.T) {
	config, err := elevatedTunConfig([]byte(`{"inbounds":[{"type":"tun"}],"log":{"output":"unused.log"},"log":{"level":"info"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(config, []byte(`"log"`)) != 1 || bytes.Contains(config, []byte("unused.log")) {
		t.Fatalf("staged JSON contains an unchecked duplicate: %s", config)
	}
}
