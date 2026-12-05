package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestDefaultDomainPoliciesCanBeEditedButNotDeleted(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	process := &fakeProcess{running: true, path: filepath.Join(s.store.GetDataDir(), "generated", "config.json")}
	s.processManager = process

	expectStatus := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
		}
	}
	getPolicies := func() []storage.Rule {
		t.Helper()
		w := request(s, "GET", "/api/rules", nil, cookie, "")
		expectStatus(w, 200)
		var response struct{ Data []storage.Rule }
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data
	}

	rules := getPolicies()
	if len(rules) != 2 || rules[0].Name != "自定义直连域名" || rules[1].Name != "自定义代理域名" ||
		rules[0].Outbound != "DIRECT" || rules[1].Outbound != "Proxy" {
		t.Fatalf("unexpected default policies: %+v", rules)
	}
	for _, rule := range rules {
		if !rule.Enabled || rule.RuleType != "domain_suffix" || len(rule.Values) != 0 {
			t.Fatalf("unexpected default policy: %+v", rule)
		}
		expectStatus(request(s, "DELETE", "/api/rules/"+rule.ID, nil, cookie, ""), 400)
	}

	direct := "/api/rules/domain-policies/" + directDomainPolicyID
	proxy := "/api/rules/domain-policies/" + proxyDomainPolicyID
	add := func(path, domain string) *httptest.ResponseRecorder {
		return request(s, "POST", path+"/domains", map[string]string{"domain": domain}, cookie, "")
	}
	edit := func(path string, previous, domains []string) *httptest.ResponseRecorder {
		return request(s, "PUT", path, map[string][]string{"previous_domains": previous, "domains": domains}, cookie, "")
	}
	expectRoute := func(host, outbound string) {
		t.Helper()
		raw, err := os.ReadFile(process.path)
		if err != nil {
			t.Fatal(err)
		}
		verdict := explainRoute(raw, host, nil)
		if verdict.Outbound != outbound || verdict.Matched == nil {
			t.Fatalf("unexpected route for %s: %+v", host, verdict)
		}
		rule, _ := verdict.Matched.Rule.(map[string]any)
		if rule["domain_suffix"] == nil {
			t.Fatalf("route for %s did not use a domain suffix: %+v", host, rule)
		}
	}

	expectStatus(add(proxy, "WWW.Example.COM."), 200)
	expectRoute("sub.www.example.com", "Proxy")
	expectStatus(add(proxy, "www.example.com"), 200)
	if process.applies != 1 {
		t.Fatalf("duplicate triggered config application: %d", process.applies)
	}
	expectStatus(edit(direct, []string{}, []string{"www.example.com", " .Lan.Example.", "lan.example"}), 200)
	expectRoute("sub.www.example.com", "DIRECT")
	expectRoute("lan.example", "DIRECT")
	expectStatus(edit(direct, []string{}, []string{"stale.example"}), 409)
	expectStatus(add(proxy, "https://www.example.com:443"), 400)

	// 快捷操作可将相同后缀切换到另一条策略，手动清空后规则仍可编辑。
	expectStatus(add(proxy, "www.example.com"), 200)
	expectRoute("www.example.com", "Proxy")
	expectStatus(edit(direct, []string{"lan.example"}, []string{}), 200)
	rules = getPolicies()
	if len(rules) != 2 {
		t.Fatalf("clearing values removed a default policy: %+v", rules)
	}
	policies := domainPolicies(rules)
	if len(policies[0].Values) != 0 || !slices.Equal(policies[1].Values, []string{"www.example.com"}) {
		t.Fatalf("unexpected saved policies: %+v", policies)
	}
	expectStatus(request(s, "PUT", proxy, map[string]bool{"enabled": false}, cookie, ""), 200)
	expectStatus(add(proxy, "another.example"), 409)
	reloaded, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	policies = domainPolicies(reloaded.GetRules())
	if policies[1].Enabled || !slices.Equal(policies[1].Values, []string{"www.example.com"}) {
		t.Fatalf("domain policy was not persisted: %+v", policies[1])
	}
}

func TestDomainPolicyEditsPreserveActiveRules(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	process := &fakeProcess{running: true, path: filepath.Join(s.store.GetDataDir(), "generated", "config.json")}
	s.processManager = process

	direct := "/api/rules/domain-policies/" + directDomainPolicyID
	proxy := "/api/rules/domain-policies/" + proxyDomainPolicyID
	edit := func(path string, values ...string) *httptest.ResponseRecorder {
		return request(s, "PUT", path, map[string][]string{"previous_domains": {}, "domains": values}, cookie, "")
	}
	if w := edit(direct, "example.com", "www.example.com", "separate.example"); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	w := request(s, "POST", proxy+"/domains", map[string]string{"domain": "www.example.com"}, cookie, "")
	if w.Code != http.StatusConflict || process.applies != 1 {
		t.Fatalf("shortcut accepted a suffix fully covered by direct: %d %s", w.Code, w.Body.String())
	}
	if w := request(s, "PUT", proxy, map[string]bool{"enabled": false}, cookie, ""); w.Code != http.StatusOK || process.applies != 1 {
		t.Fatalf("disabling an empty policy reloaded the core: %d %s", w.Code, w.Body.String())
	}
	if w := edit(proxy, "separate.example"); w.Code != http.StatusOK || process.applies != 1 {
		t.Fatalf("editing a disabled policy reloaded the core: %d %s", w.Code, w.Body.String())
	}
	policies := domainPolicies(s.store.GetRules())
	if !slices.Equal(policies[0].Values, []string{"example.com", "www.example.com", "separate.example"}) ||
		policies[1].Enabled || !slices.Equal(policies[1].Values, []string{"separate.example"}) {
		t.Fatalf("editing the disabled policy changed the live policy: %+v", policies)
	}
	if w := request(s, "PUT", proxy, map[string]bool{"enabled": true}, cookie, ""); w.Code != http.StatusOK || process.applies != 2 {
		t.Fatalf("enabling the populated policy failed: %d %s", w.Code, w.Body.String())
	}
	policies = domainPolicies(s.store.GetRules())
	if !slices.Equal(policies[0].Values, []string{"example.com", "www.example.com"}) ||
		!policies[1].Enabled || !slices.Equal(policies[1].Values, []string{"separate.example"}) {
		t.Fatalf("enabling the policy did not move the shared suffix: %+v", policies)
	}
}
