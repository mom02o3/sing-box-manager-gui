package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

func backupTestPreview(t *testing.T, s *Server, path string, raw json.RawMessage, cookie *http.Cookie) backupPreview {
	t.Helper()
	method := http.MethodPost
	if raw == nil {
		method = http.MethodGet
	}
	w := request(s, method, "/api"+backupAPI+path, raw, cookie, "")
	var body struct{ Data backupPreview }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Data.Revision == "" {
		t.Fatalf("preview %s: %d %s", path, w.Code, w.Body.String())
	}
	return body.Data
}

func backupTestExport(t *testing.T, s *Server, parts string, cookie *http.Cookie) json.RawMessage {
	t.Helper()
	w := request(s, http.MethodGet, "/api"+backupAPI+"/export?sections="+parts, nil, cookie, "")
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("export: %d %v", w.Code, w.Header())
	}
	return w.Body.Bytes()
}

func TestSettingsBackupAcrossCLIAndDesktop(t *testing.T) {
	cli := testServer(t)
	cliCookie := setup(t, cli)
	data := cli.store.Snapshot()
	data.Rules = []storage.Rule{{ID: "transfer", Name: "Transfer", RuleType: "domain", Values: []string{"sync.example"}, Outbound: "DIRECT", Enabled: true}}
	data.Settings.LogLevel = "warn"
	data.Settings.ClashAPISecret = "cli-local-secret"
	data.Settings.WebPort = 9099
	if err := cli.store.Replace(data); err != nil {
		t.Fatal(err)
	}
	if response := request(cli, http.MethodGet, "/api"+backupAPI+"/export?sections=rules", nil, nil, ""); response.Code != 401 {
		t.Fatal(response.Code)
	}
	raw := backupTestExport(t, cli, "rules,general", cliCookie)
	doc, err := parseSettingsBackup(raw)
	if err != nil || len(doc.Sections) != 2 || doc.Sections["rules"] == nil || doc.Sections["general"] == nil {
		t.Fatal("export did not honor the selection", err)
	}
	if strings.Contains(string(raw), "cli-local-secret") || strings.Contains(string(raw), `"web_port"`) {
		t.Fatal("export contains host-specific settings")
	}

	dir := t.TempDir()
	desktopStore, err := storage.NewDesktopJSONStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "generated", "config.json")
	desktop := NewDesktopServer(desktopStore, daemon.NewProcessManager("", path, dir), "sbm", 19090, "test", "desktop-session")
	core := &fakeProcess{path: path, running: true}
	desktop.processManager = core
	desktopCookie := &http.Cookie{Name: desktopCookieName, Value: "desktop-session"}
	old := desktopStore.Snapshot()
	preview := backupTestPreview(t, desktop, "/preview?sections=rules", raw, desktopCookie)
	if preview.Blocker != "" || len(preview.Changes) != 1 || !preview.Changes[0].Changed || preview.Changes[0].After != 1 || len(desktopStore.Snapshot().Rules) != 0 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	base := "/api" + backupAPI
	// A preview of rules cannot authorize importing general settings as well.
	w := request(desktop, "POST", base+"/import?sections=rules,general&revision="+preview.Revision, raw, desktopCookie, "")
	if w.Code != 409 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = request(desktop, "POST", base+"/import?sections=rules&revision="+preview.Revision, raw, desktopCookie, "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := desktopStore.Snapshot()
	if !reflect.DeepEqual(got.Rules, data.Rules) || !reflect.DeepEqual(got.Settings, old.Settings) || !got.BackupPendingApply || got.BackupRecoveryID == "" {
		t.Fatal("partial import changed unselected settings or failed to save the selected rules")
	}
	reopened, err := storage.NewDesktopJSONStore(dir)
	if err != nil || !reopened.BackupPendingApply() || reopened.BackupRecoveryID() != got.BackupRecoveryID {
		t.Fatal("pending state was not persisted", err)
	}
	recoveryFile, err := os.Stat(desktop.backupRecoveryPath(got.BackupRecoveryID))
	if err != nil || recoveryFile.Mode().Perm()&0077 != 0 {
		t.Fatal("recovery point is unavailable or has overly broad permissions", err)
	}
	if err := desktop.autoApplyConfig(); err != nil || core.applies != 0 {
		t.Fatal("backup triggered automatic application", err)
	}
	w = request(desktop, "POST", "/api/config/apply", nil, desktopCookie, "")
	if w.Code != 200 || desktopStore.BackupPendingApply() || core.applies != 1 {
		t.Fatal(w.Code, w.Body.String())
	}

	// Transfer in the other direction, with Desktop's default DNS settings.
	desktopData := desktopStore.Snapshot()
	desktopData.Settings.DirectDNS = "https://dns.example/dns-query"
	if err := desktopStore.Replace(desktopData); err != nil {
		t.Fatal(err)
	}
	dns := backupTestExport(t, desktop, "dns", desktopCookie)
	preview = backupTestPreview(t, cli, "/preview?sections=dns", dns, cliCookie)
	w = request(cli, "POST", base+"/import?sections=dns&revision="+preview.Revision, dns, cliCookie, "")
	if w.Code != 200 || cli.store.GetSettings().DirectDNS != desktopData.Settings.DirectDNS || cli.store.GetSettings().ClashAPISecret != "cli-local-secret" {
		t.Fatal(w.Code, w.Body.String())
	}

	preview = backupTestPreview(t, desktop, "/recovery", nil, desktopCookie)
	w = request(desktop, "POST", base+"/recovery?revision="+preview.Revision, nil, desktopCookie, "")
	if w.Code != 200 || len(desktopStore.Snapshot().Rules) != 0 || desktopStore.GetSettings().DirectDNS != desktopData.Settings.DirectDNS || core.applies != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestSettingsBackupRejectsMissingDependenciesAndStalePreview(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	base := "/api" + backupAPI
	missing := json.RawMessage(`{"format":"sbm-settings-backup","version":1,"sections":{"filters":[{"id":"filter","name":"Migrated","mode":"select","enabled":true,"subscriptions":["source-sub"],"node_tags":["source-node"]}]}}`)
	preview := backupTestPreview(t, s, "/preview?sections=filters", missing, cookie)
	if !strings.Contains(preview.Blocker, "缺少") {
		t.Fatalf("missing dependency was not reported: %+v", preview)
	}
	if w := request(s, "POST", base+"/import?sections=filters&revision="+preview.Revision, missing, cookie, ""); w.Code != 400 || len(s.store.Snapshot().Filters) != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request(s, "POST", base+"/preview?sections=rules", json.RawMessage(`{"outbounds":[]}`), cookie, ""); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	malformed := json.RawMessage(`{"format":"sbm-settings-backup","version":1,"sections":{"general":{"log_level":"warn"}}}`)
	if w := request(s, "POST", base+"/preview?sections=general", malformed, cookie, ""); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	raw := json.RawMessage(`{"format":"sbm-settings-backup","version":1,"sections":{"rule_groups":[]}}`)
	preview = backupTestPreview(t, s, "/preview?sections=rule_groups", raw, cookie)
	settings := s.store.GetSettings()
	settings.LogLevel = "debug"
	if err := s.store.UpdateSettings(settings); err != nil {
		t.Fatal(err)
	}
	if w := request(s, "POST", base+"/import?sections=rule_groups&revision="+preview.Revision, raw, cookie, ""); w.Code != 409 || s.store.BackupRecoveryID() != "" {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestSettingsBackupTransfersDependenciesTogether(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	base := "/api" + backupAPI
	node := storage.Node{Tag: "subscription-node", Type: "socks", Server: "192.0.2.5", ServerPort: 1080}
	data := s.store.Snapshot()
	data.Subscriptions = []storage.Subscription{{ID: "subscription", Name: "Subscription", URL: "https://example.org/sub", Enabled: true,
		Nodes: []storage.Node{node}, ExclusionID: "exclude"}}
	data.SubscriptionExclusions = []storage.SubscriptionExclusion{{ID: "exclude", Name: "Exclude", Keywords: []string{"test"}}}
	node.Tag = "manual-node"
	data.ManualNodes = []storage.ManualNode{{ID: "node", Node: node, Enabled: true}}
	data.Filters = []storage.Filter{{ID: "filter", Name: "Backup-Filter", Mode: "select", Enabled: true,
		Subscriptions: []string{"subscription"}, NodeTags: []string{"subscription-node"}}}
	data.CustomRuleSets = []storage.CustomRuleSet{{Tag: "custom-backup", Name: "Backup Set", Source: storage.CustomRuleSetSource{
		Version: 1, Rules: []map[string]json.RawMessage{{"domain": json.RawMessage(`["set.example"]`)}},
	}}}
	data.Rules = []storage.Rule{{ID: "rule", Name: "Rule with dependencies", RuleType: storage.CustomRuleSetType,
		Values: []string{"custom-backup"}, Outbound: "Backup-Filter", Enabled: true}}
	data.Settings.LogLevel = "warn"
	sections := "rules,custom_rule_sets,filters,subscriptions,manual_nodes,general"
	if err := s.store.Replace(data); err != nil {
		t.Fatal(err)
	}
	raw := backupTestExport(t, s, sections, cookie)

	target := testServer(t)
	targetCookie := setup(t, target)
	preview := backupTestPreview(t, target, "/preview?sections=rules", raw, targetCookie)
	if !strings.Contains(preview.Blocker, "自定义规则集不存在") {
		t.Fatalf("rule-set dependency was not reported: %+v", preview)
	}
	preview = backupTestPreview(t, target, "/preview?sections="+sections, raw, targetCookie)
	if preview.Blocker != "" || !reflect.DeepEqual(preview.Changes[len(preview.Changes)-1].Fields, []string{"log_level"}) {
		t.Fatalf("unexpected combined preview: %+v", preview)
	}
	w := request(target, "POST", base+"/import?sections="+sections+"&revision="+preview.Revision, raw, targetCookie, "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if got := backupTestExport(t, target, sections, targetCookie); string(got) != string(raw) {
		t.Fatal("export after restoring dependencies differed from the original backup")
	}
}

func TestSettingsBackupTransfersConfigPatch(t *testing.T) {
	source := testServer(t)
	sourceCookie := setup(t, source)
	patch := storage.ConfigPatch{
		Draft:     `[{"op":"add","select":"$.outbounds[?@.tag == \"DIRECT\"]","path":"/connect_timeout","value":"5s"}]`,
		Published: `[{"op":"add","path":"/route/rules/-","value":{"domain_suffix":["patch.example"],"action":"route","outbound":"DIRECT"}}]`,
	}
	if err := source.store.UpdateConfigPatch(patch); err != nil {
		t.Fatal(err)
	}
	raw := backupTestExport(t, source, "config_patch", sourceCookie)
	if doc, err := parseSettingsBackup(raw); err != nil || len(doc.Sections) != 1 || !strings.Contains(string(doc.Sections["config_patch"]), `"published"`) {
		t.Fatal("export did not include the config patch", err)
	}

	base := "/api" + backupAPI
	target := testServer(t)
	targetCookie := setup(t, target)
	preview := backupTestPreview(t, target, "/preview?sections=config_patch", raw, targetCookie)
	if preview.Blocker != "" || len(preview.Changes) != 1 || !preview.Changes[0].Changed ||
		!reflect.DeepEqual(preview.Changes[0].Fields, []string{"draft", "published"}) || target.store.GetConfigPatch() != (storage.ConfigPatch{}) {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	w := request(target, "POST", base+"/import?sections=config_patch&revision="+preview.Revision, raw, targetCookie, "")
	if w.Code != 200 || target.store.GetConfigPatch() != patch || !target.store.BackupPendingApply() {
		t.Fatal(w.Code, w.Body.String(), target.store.GetConfigPatch())
	}
	if got := backupTestExport(t, target, "config_patch", targetCookie); string(got) != string(raw) {
		t.Fatal("export after importing the config patch differed from the original backup")
	}
	// 恢复点带回导入前的空补丁。
	preview = backupTestPreview(t, target, "/recovery", nil, targetCookie)
	w = request(target, "POST", base+"/recovery?revision="+preview.Revision, nil, targetCookie, "")
	if w.Code != 200 || target.store.GetConfigPatch() != (storage.ConfigPatch{}) {
		t.Fatal(w.Code, w.Body.String(), target.store.GetConfigPatch())
	}
	// 非法补丁文本在预览阶段就被拒绝。
	invalid := json.RawMessage(`{"format":"sbm-settings-backup","version":1,"sections":{"config_patch":{"draft":"{}","published":""}}}`)
	if w := request(target, "POST", base+"/preview?sections=config_patch", invalid, targetCookie, ""); w.Code != 400 {
		t.Fatal(w.Code, w.Body.String())
	}
	// 在本机候选配置上无法生效的补丁会给出阻断原因，且不会写入。
	unmatched := json.RawMessage(`{"format":"sbm-settings-backup","version":1,"sections":{"config_patch":{"draft":"","published":"[{\"op\":\"add\",\"select\":\"$.outbounds[?@.tag == \\\"missing-tag\\\"]\",\"path\":\"/connect_timeout\",\"value\":\"5s\"}]"}}}`)
	preview = backupTestPreview(t, target, "/preview?sections=config_patch", unmatched, targetCookie)
	if !strings.Contains(preview.Blocker, "已发布补丁无法应用到本机配置") {
		t.Fatalf("unmatched selector was not reported: %+v", preview)
	}
	if w := request(target, "POST", base+"/import?sections=config_patch&revision="+preview.Revision, unmatched, targetCookie, ""); w.Code != 400 || target.store.GetConfigPatch() != (storage.ConfigPatch{}) {
		t.Fatal(w.Code, w.Body.String(), target.store.GetConfigPatch())
	}
	// 未启用 jail 时，写入 jail 命名空间的补丁导入后内核无法启动，预览阶段就要拦截。
	jailed := json.RawMessage(`{"format":"sbm-settings-backup","version":1,"sections":{"config_patch":{"draft":"","published":"[{\"op\":\"add\",\"path\":\"/network_namespaces\",\"value\":[{\"type\":\"unshare\",\"tag\":\"jail\",\"pid_file\":\"/run/user/1000/sbm-jail.pid\"}]}]"}}}`)
	preview = backupTestPreview(t, target, "/preview?sections=config_patch", jailed, targetCookie)
	if !strings.Contains(preview.Blocker, "未启用 jail") {
		t.Fatalf("jail patch was not reported: %+v", preview)
	}
	if w := request(target, "POST", base+"/import?sections=config_patch&revision="+preview.Revision, jailed, targetCookie, ""); w.Code != 400 || target.store.GetConfigPatch() != (storage.ConfigPatch{}) {
		t.Fatal(w.Code, w.Body.String(), target.store.GetConfigPatch())
	}
}
