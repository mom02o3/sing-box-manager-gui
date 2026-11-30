package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

const ngrokRuleSetSource = `{"version":1,"rules":[{"domain_suffix":["ngrok-free.app","ngrok-agent.com","ngrok.com","ngrok.zendesk.com"]}]}`

func TestCustomRuleSetLifecycle(t *testing.T) {
	s := testServer(t)
	process := &fakeProcess{path: s.resolvePath(s.store.GetSettings().ConfigPath), running: true}
	s.processManager = process
	cookie := setup(t, s)
	const path = "/api/custom-rule-sets"
	call := func(method, path string, body any, expected int) *httptest.ResponseRecorder {
		t.Helper()
		w := request(s, method, path, body, cookie, "")
		if w.Code != expected {
			t.Fatalf("%s %s got %d: %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	summaries := func(w *httptest.ResponseRecorder) []customRuleSetSummary {
		t.Helper()
		var response struct {
			Data []customRuleSetSummary
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data
	}

	if empty := summaries(call("GET", path, nil, 200)); empty == nil || len(empty) != 0 {
		t.Fatal("old data should have an empty list", empty)
	}
	create := map[string]any{"name": "ngrok", "source": json.RawMessage(ngrokRuleSetSource)}
	set := summaries(call("POST", path, create, 201))[0]
	if set.Version != 1 || set.RuleCount != 1 || set.MatchCounts["domain_suffix"] != 4 || process.applies != 0 {
		t.Fatal(set, process.applies)
	}

	rule := storage.Rule{Name: "ngrok 直连", RuleType: "rule_set", Values: []string{"missing"}, Outbound: "DIRECT", Priority: 10}
	call("POST", "/api/rules", rule, 400)
	rule.Values[0] = set.Tag
	createdRule := call("POST", "/api/rules", rule, 200)
	var response struct {
		Data storage.Rule
	}
	if err := json.Unmarshal(createdRule.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	rule = response.Data
	setPath := path + "/" + set.Tag
	deletePath := setPath + "?revision=" + set.Revision
	call("DELETE", deletePath, nil, 409)
	refs := summaries(call("GET", path, nil, 200))[0].References
	if len(refs) != 1 || refs[0] != "ngrok 直连（已停用）" {
		t.Fatal(refs)
	}
	rule.Enabled = true
	call("PUT", "/api/rules/"+rule.ID, rule, 200)
	applies := process.applies
	raw, err := os.ReadFile(process.path)
	if err != nil || !strings.Contains(string(raw), "ngrok.zendesk.com") || !strings.Contains(string(raw), `"type": "inline"`) {
		t.Fatal(err, string(raw))
	}

	edit := map[string]any{"revision": set.Revision, "name": "ngrok 新名称", "source": json.RawMessage(ngrokRuleSetSource)}
	renamed := summaries(call("PUT", setPath, edit, 200))[0]
	if renamed.Tag != set.Tag || renamed.Name == set.Name || process.applies != applies {
		t.Fatal("a rename should keep the tag and avoid reapplying", renamed, process.applies)
	}
	call("PUT", setPath, edit, 409)
	edit["revision"] = renamed.Revision
	edit["source"] = json.RawMessage(`{"version":5,"rules":[{"domain_suffix":"new.ngrok.com"}]}`)
	replaced := summaries(call("PUT", setPath, edit, 200))[0]
	raw, err = os.ReadFile(process.path)
	if err != nil || process.applies != applies+1 || !strings.Contains(string(raw), "new.ngrok.com") || strings.Contains(string(raw), "ngrok.zendesk.com") {
		t.Fatal("replacement did not reach the applied configuration", err, process.applies)
	}
	reopened, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := reopened.Snapshot().CustomRuleSets[0]
	if saved.Tag != set.Tag || saved.Source.Version != 5 || len(replaced.References) != 1 {
		t.Fatal(saved, replaced)
	}
	call("DELETE", setPath+"?revision="+replaced.Revision, nil, 409)
	call("DELETE", "/api/rules/"+rule.ID, nil, 200)
	call("DELETE", setPath+"?revision="+replaced.Revision, nil, 200)
	call("GET", setPath, nil, 404)
}

func TestCustomRuleSetReferencedOnlyByPatch(t *testing.T) {
	s := testServer(t)
	data := s.store.Snapshot()
	data.RuleGroups = nil
	source, err := storage.ParseCustomRuleSetSource(json.RawMessage(ngrokRuleSetSource))
	if err != nil {
		t.Fatal(err)
	}
	const tag = "custom-ngrok"
	set := storage.CustomRuleSet{Tag: tag, Name: "ngrok", Source: source}
	rule := storage.Rule{ID: "ngrok-rule", Name: "ngrok", RuleType: "rule_set", Values: []string{tag}, Outbound: "DIRECT", Enabled: true}
	data.CustomRuleSets = []storage.CustomRuleSet{set}
	data.Rules = []storage.Rule{rule}
	if err := s.store.Replace(data); err != nil {
		t.Fatal(err)
	}
	core := &fakeProcess{path: s.resolvePath(data.Settings.ConfigPath), running: true}
	s.processManager = core
	cookie := setup(t, s)
	call := func(method, path string, payload any, status int) string {
		t.Helper()
		w := request(s, method, path, payload, cookie, "")
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	saveDraft := func(text string) {
		t.Helper()
		call("PUT", "/api/config/patch", map[string]string{"revision": patchRevision(s.store.GetConfigPatch()), "patch": text}, 200)
	}
	publish := func() {
		t.Helper()
		var result struct {
			Data struct{ Revision string }
		}
		if err := json.Unmarshal([]byte(call("POST", "/api/config/check?patch=draft", nil, 200)), &result); err != nil {
			t.Fatal(err)
		}
		call("POST", "/api/config/apply?patch=draft", map[string]string{"revision": result.Data.Revision}, 200)
	}

	patch := fmt.Sprintf(`[{"op":"add","path":"/route/rules/-","value":{"type":"logical","mode":"and","rules":[{"rule_set":%q},{"network":"tcp"}],"action":"route","outbound":"DIRECT"}}]`, tag)
	saveDraft(patch)
	publish()
	rule.Enabled = false
	call("PUT", "/api/rules/"+rule.ID, rule, 200)
	call("DELETE", "/api/rules/"+rule.ID, nil, 200)
	raw, err := os.ReadFile(core.path)
	if err != nil || strings.Count(string(raw), `"tag": "custom-ngrok"`) != 1 || !strings.Contains(string(raw), "ngrok.zendesk.com") {
		t.Fatal("published patch lost the rule set after the last normal reference was disabled or removed", err, string(raw))
	}
	checkKernelStartsWithPatchedRuleSet(t, raw)

	const setPath = "/api/custom-rule-sets/" + tag
	deleteSet := func(status int) string {
		t.Helper()
		current := s.store.Snapshot().CustomRuleSets[0]
		return call("DELETE", setPath+"?revision="+customRuleSetRevision(current), nil, status)
	}
	if body := deleteSet(409); !strings.Contains(body, publishedPatchReference) {
		t.Fatal(body)
	}
	if body := call("GET", "/api/custom-rule-sets", nil, 200); !strings.Contains(body, publishedPatchReference) {
		t.Fatal(body)
	}
	beforeApply := core.applies
	call("PUT", setPath, map[string]any{
		"name": set.Name, "revision": customRuleSetRevision(set),
		"source": json.RawMessage(`{"version":5,"rules":[{"domain_suffix":"updated.ngrok.com"}]}`),
	}, 200)
	raw, err = os.ReadFile(core.path)
	if err != nil || core.applies != beforeApply+1 || !strings.Contains(string(raw), "updated.ngrok.com") {
		t.Fatal("replacing a patch-only rule set did not auto-apply", err, core.applies)
	}

	saveDraft("[]")
	publish()
	saveDraft(patch)
	call("POST", "/api/config/check?patch=draft", nil, 200)
	if body := deleteSet(409); !strings.Contains(body, "JSON Patch 草案") {
		t.Fatal(body)
	}
	saveDraft("[]")
	deleteSet(200)
}

func checkKernelStartsWithPatchedRuleSet(t *testing.T, raw []byte) {
	t.Helper()
	binary := os.Getenv("SBM_TEST_SINGBOX")
	if binary == "" {
		return
	}
	// 保留生成的规则和 DNS，关闭监听和宿主网络接口探测。
	var config map[string]json.RawMessage
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	delete(config, "inbounds")
	delete(config, "experimental")
	var route map[string]json.RawMessage
	if err := json.Unmarshal(config["route"], &route); err != nil {
		t.Fatal(err)
	}
	delete(route, "auto_detect_interface")
	routeJSON, err := json.Marshal(route)
	if err != nil {
		t.Fatal(err)
	}
	config["route"] = routeJSON
	raw, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "run", "-c", path)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if ctx.Err() != context.DeadlineExceeded || !strings.Contains(string(out), "sing-box started") {
		t.Fatalf("kernel did not start: %v\n%s", err, out)
	}
}

func TestCustomRuleSetSourceVersionsAndInvalidContent(t *testing.T) {
	for _, version := range []string{"1", "2", "3", "4", "5"} {
		raw := strings.Replace(ngrokRuleSetSource, `"version":1`, `"version":`+version, 1)
		if _, err := storage.ParseCustomRuleSetSource(json.RawMessage(raw)); err != nil {
			t.Fatalf("version %s: %v", version, err)
		}
	}
	for _, tc := range []struct{ source, want string }{
		{`{"version":6,"rules":[{"domain":"example.com"}]}`, "version"},
		{`{"version":1,"rules":[]}`, "rules"},
		{`{"version":1,"rules":[{}]}`, "rules[0]"},
		{`{"version":1,"rules":[{"domain":["example.com"],"ip_cidr":["192.0.2.0/24"]}]}`, "rules[0].ip_cidr"},
		{`{"version":1,"rules":[{"domain_regex":"("}]}`, "rules[0].domain_regex"},
		{`{"version":1,"rules":[{"domain_suffix":[null]}]}`, "rules[0].domain_suffix"},
	} {
		if _, err := storage.ParseCustomRuleSetSource(json.RawMessage(tc.source)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("input %s: expected error at %s, got %v", tc.source, tc.want, err)
		}
	}
}
