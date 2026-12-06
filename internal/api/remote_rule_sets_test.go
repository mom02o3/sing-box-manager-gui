package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

type remoteRuleSetProcess struct {
	*fakeProcess
	failApply bool
}

func (p *remoteRuleSetProcess) ApplyConfig(raw []byte) error {
	if p.failApply {
		return errors.New("simulated apply failure")
	}
	return p.fakeProcess.ApplyConfig(raw)
}

func TestRemoteCustomRuleSetUsesKernelAndOptionalMirror(t *testing.T) {
	s := testServer(t)
	data := s.store.Snapshot()
	data.RuleGroups = nil
	data.Settings.GithubProxy = "https://mirror.example/"
	if err := s.store.Replace(data); err != nil {
		t.Fatal(err)
	}
	core := &remoteRuleSetProcess{fakeProcess: &fakeProcess{path: s.resolvePath(data.Settings.ConfigPath), running: true}}
	s.processManager = core
	cookie := setup(t, s)

	const path = "/api/custom-rule-sets"
	call := func(method, path string, payload any, status int) []customRuleSetSummary {
		t.Helper()
		w := request(s, method, path, payload, cookie, "")
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		var result struct{ Data []customRuleSetSummary }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Data
	}
	for _, invalid := range []map[string]any{
		{"url": "file:///rules.srs"},
		{"url": "https://rules.invalid/download"},
		{"url": "https://rules.invalid/rules.json", "format": "inline"},
		{"url": "https://rules.invalid/rules.json", "interval_minutes": 0},
	} {
		call(http.MethodPost, path, map[string]any{"name": "invalid", "remote": invalid}, http.StatusBadRequest)
	}
	// 保存未引用的规则集只处理元数据，源地址故意不可解析。
	const sourceURL = "https://rules.invalid/rules.SRS?version=1"
	remote := map[string]any{"url": sourceURL + "#discard"}
	set := call(http.MethodPost, path, map[string]any{"name": "SRS", "remote": remote}, http.StatusCreated)[0]
	if set.Remote == nil || set.Remote.URL != sourceURL || set.Remote.Format != storage.RuleSetFormatBinary ||
		set.Remote.IntervalMinutes != 1440 || set.Remote.UseGitHubProxy || set.RuleCount != 0 || core.applies != 0 {
		t.Fatal(set, core.applies)
	}
	rule := storage.Rule{Name: "remote", RuleType: "rule_set", Values: []string{set.Tag}, Outbound: "DIRECT", Enabled: true}
	if w := request(s, http.MethodPost, "/api/rules", rule, cookie, ""); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	readConfig := func(wantURL, wantInterval string) {
		t.Helper()
		raw, err := os.ReadFile(core.path)
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Route struct {
				RuleSet []map[string]any `json:"rule_set"`
			}
		}
		if err := json.Unmarshal(raw, &config); err != nil || len(config.Route.RuleSet) != 1 {
			t.Fatal(err, config.Route.RuleSet)
		}
		definition := config.Route.RuleSet[0]
		client, _ := definition["http_client"].(map[string]any)
		if definition["tag"] != set.Tag || definition["type"] != "remote" || definition["format"] != "binary" ||
			definition["url"] != wantURL || definition["update_interval"] != wantInterval || definition["rules"] != nil ||
			definition["download_detour"] != nil || client["domain_resolver"] != "dns_direct" {
			t.Fatal(definition)
		}
	}
	readConfig(sourceURL, "1440m")
	before := core.applies
	setPath := path + "/" + set.Tag
	edit := map[string]any{"name": "renamed", "revision": set.Revision, "remote": remote}
	set = call(http.MethodPut, setPath, edit, http.StatusOK)[0]
	if core.applies != before {
		t.Fatal("renaming a rule set reapplied the config")
	}
	edit["revision"] = set.Revision
	remote["use_github_proxy"], remote["interval_minutes"] = true, 90
	set = call(http.MethodPut, setPath, edit, http.StatusOK)[0]
	if !set.Remote.UseGitHubProxy || core.applies != before+1 {
		t.Fatal(set, core.applies)
	}
	readConfig(data.Settings.GithubProxy+sourceURL, "90m")
	edit["revision"] = set.Revision
	remote["use_github_proxy"] = false
	core.failApply = true
	call(http.MethodPut, setPath, edit, http.StatusInternalServerError)
	readConfig(data.Settings.GithubProxy+sourceURL, "90m")

	reopened, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := reopened.Snapshot().CustomRuleSets[0]
	if saved.Tag != set.Tag || *saved.Remote != *set.Remote || len(saved.Source.Rules) != 0 {
		t.Fatal(saved)
	}
}

func TestLegacyRemoteCustomRuleSetUsesSourceFormat(t *testing.T) {
	s := testServer(t)
	data := s.store.Snapshot()
	data.RuleGroups = nil
	source, err := storage.ParseCustomRuleSetSource(json.RawMessage(ngrokRuleSetSource))
	if err != nil {
		t.Fatal(err)
	}
	const tag = "custom-legacy"
	const address = "https://rules.invalid/download"
	data.CustomRuleSets = []storage.CustomRuleSet{{Tag: tag, Source: source, Remote: &storage.RemoteRuleSet{URL: address}}}
	data.Rules = []storage.Rule{{Name: "remote", RuleType: "rule_set", Values: []string{tag}, Outbound: "DIRECT", Enabled: true}}
	if err := s.store.Replace(data); err != nil {
		t.Fatal(err)
	}
	s.store, err = storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := s.store.Snapshot().CustomRuleSets[0]
	if saved.Tag != tag || saved.Remote.Format != storage.RuleSetFormatSource || saved.Remote.IntervalMinutes != 1440 || len(saved.Source.Rules) != 0 {
		t.Fatal(saved)
	}
	raw, err := s.buildConfig()
	if err != nil || !strings.Contains(raw, `"type": "remote"`) || !strings.Contains(raw, `"format": "source"`) ||
		!strings.Contains(raw, address) || strings.Contains(raw, "ngrok-free.app") {
		t.Fatal(err, raw)
	}
}
