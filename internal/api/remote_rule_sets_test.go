package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

type remoteRuleSetTestResponse struct {
	Data         []customRuleSetSummary `json:"data"`
	Application  string                 `json:"application"`
	RefreshError string                 `json:"refresh_error"`
}

func remoteRuleSetTestRequest(t *testing.T, s *Server, cookie *http.Cookie, method, path string, payload any, status int) remoteRuleSetTestResponse {
	t.Helper()
	w := request(s, method, path, payload, cookie, "")
	if w.Code != status {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	var result remoteRuleSetTestResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

type remoteRuleSetCheckProcess struct {
	*fakeProcess
	failApply bool
}

func (p *remoteRuleSetCheckProcess) CheckConfig(raw []byte) error {
	if strings.Contains(string(raw), "rejected.example") {
		return fmt.Errorf("simulated config rejection")
	}
	return p.fakeProcess.CheckConfig(raw)
}

func (p *remoteRuleSetCheckProcess) ApplyConfig(raw []byte) error {
	if p.failApply {
		return fmt.Errorf("simulated apply failure after validation")
	}
	return p.fakeProcess.ApplyConfig(raw)
}

func TestRemoteCustomRuleSetRefreshLifecycle(t *testing.T) {
	var hits atomic.Int32
	var body atomic.Value
	body.Store(ngrokRuleSetSource)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/rules.json" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body.Load().(string))
	}))
	defer source.Close()
	s := testServer(t)
	core := &remoteRuleSetCheckProcess{fakeProcess: &fakeProcess{path: s.resolvePath(s.store.GetSettings().ConfigPath), running: true}}
	s.processManager = core
	cookie := setup(t, s)
	const path = "/api/custom-rule-sets"
	call := func(method, path string, payload any, status int) remoteRuleSetTestResponse {
		t.Helper()
		return remoteRuleSetTestRequest(t, s, cookie, method, path, payload, status)
	}
	call("POST", path, map[string]any{"name": "invalid", "remote": map[string]string{"url": "file:///rules.json"}}, 400)
	call("POST", path, map[string]any{"name": "invalid", "remote": map[string]string{"url": source.URL + "/missing"}}, 422)
	set := call("POST", path, map[string]any{"name": "ngrok", "remote": map[string]string{"url": source.URL + "/rules.json"}}, 201).Data[0]
	if set.Remote == nil || set.Remote.IntervalMinutes != 1440 || set.Remote.LastSuccessAt.IsZero() ||
		set.MatchCounts["domain_suffix"] != 4 || core.applies != 0 {
		t.Fatal(set, core.applies)
	}
	rule := storage.Rule{Name: "ngrok", RuleType: "rule_set", Values: []string{set.Tag}, Outbound: "DIRECT", Enabled: true}
	if w := request(s, "POST", "/api/rules", rule, cookie, ""); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	next := set.Remote.LastAttemptAt.Add(24 * time.Hour)
	beforeApply, beforeHits := core.applies, hits.Load()
	body.Store(`{"version":5,"rules":[{"domain_suffix":"updated.ngrok.com"}]}`)
	s.refreshDueRemoteRuleSets(context.Background(), next.Add(-time.Second))
	if hits.Load() != beforeHits {
		t.Fatal("refreshed before the configured interval")
	}
	s.refreshDueRemoteRuleSets(context.Background(), next)
	set = call("GET", path, nil, 200).Data[0]
	raw, err := os.ReadFile(core.path)
	if err != nil || core.applies != beforeApply+1 || hits.Load() != beforeHits+1 ||
		!strings.Contains(string(raw), "updated.ngrok.com") || !strings.Contains(string(raw), set.Tag) ||
		set.Version != 5 || set.MatchCounts["domain_suffix"] != 1 {
		t.Fatal(set, core.applies, hits.Load(), err)
	}
	setPath := path + "/" + set.Tag
	beforeApply = core.applies
	for _, bad := range []string{
		`{"version":5,"rules":[{"ip_cidr":"192.0.2.0/24"}]}`,
		`{"version":5,"rules":[{"domain_suffix":"rejected.example"}]}`,
	} {
		body.Store(bad)
		attempt := call("POST", setPath+"/refresh", nil, 200)
		failed := attempt.Data[0]
		if attempt.RefreshError == "" || failed.Remote.LastError == "" || failed.Revision != set.Revision ||
			!failed.Remote.LastSuccessAt.Equal(set.Remote.LastSuccessAt) || core.applies != beforeApply {
			t.Fatal(attempt, core.applies)
		}
	}
	body.Store(`{"version":5,"rules":[{"domain_suffix":"updated.ngrok.com"}]}`)
	retry := call("POST", setPath+"/refresh", nil, 200)
	if retry.RefreshError != "" || retry.Application != "unchanged" || retry.Data[0].Remote.LastError != "" ||
		retry.Data[0].Revision != set.Revision || core.applies != beforeApply {
		t.Fatal(retry, core.applies)
	}
	set = retry.Data[0]
	body.Store(`{"version":5,"rules":[{"domain_suffix":"retry.ngrok.com"}]}`)
	core.failApply = true
	failed := call("POST", setPath+"/refresh", nil, 200)
	if failed.Application != "failed" || failed.RefreshError == "" || failed.Data[0].Revision != set.Revision ||
		!failed.Data[0].Remote.LastSuccessAt.Equal(set.Remote.LastSuccessAt) {
		t.Fatal("failed application replaced the previous successful content", failed)
	}
	core.failApply = false
	retry = call("POST", setPath+"/refresh", nil, 200)
	raw, err = os.ReadFile(core.path)
	if err != nil || retry.Application != "applied" || retry.RefreshError != "" ||
		core.applies != beforeApply+1 || !strings.Contains(string(raw), "retry.ngrok.com") {
		t.Fatal("the same remote content was not retried", retry, core.applies, err)
	}
	set = retry.Data[0]

	beforeHits = hits.Load()
	set = call("PUT", setPath, map[string]any{
		"name": "ngrok", "revision": set.Revision, "remote": map[string]any{"url": source.URL + "/rules.json", "interval_minutes": 0},
	}, 200).Data[0]
	s.refreshDueRemoteRuleSets(context.Background(), next.Add(48*time.Hour))
	if hits.Load() != beforeHits || set.Remote.IntervalMinutes != 0 {
		t.Fatal("manual-only setting fetched automatically", set.Remote)
	}
	call("PUT", setPath, map[string]any{
		"name": "ngrok", "revision": set.Revision, "remote": map[string]any{"url": source.URL + "/missing"},
	}, 422)
	body.Store(`{"version":5,"rules":[{"domain_suffix":"different.ngrok.com"}]}`)
	core.failApply = true
	call("PUT", setPath, map[string]any{
		"name": "ngrok", "revision": set.Revision, "remote": map[string]any{"url": source.URL + "/rules.json?changed=1"},
	}, 500)
	reopened, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil {
		t.Fatal(err)
	}
	saved := reopened.Snapshot().CustomRuleSets[0]
	if saved.Tag != set.Tag || saved.Remote.URL != source.URL+"/rules.json" || saved.Remote.IntervalMinutes != 0 ||
		!strings.Contains(string(saved.Source.Rules[0]["domain_suffix"]), "retry.ngrok.com") {
		t.Fatal(saved)
	}
}

func TestRemoteRuleSetDiscardsStaleScheduledDownload(t *testing.T) {
	var blocked atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old":
			if blocked.Load() {
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, `{"version":5,"rules":[{"domain":"old.example"}]}`)
		case "/new":
			fmt.Fprint(w, `{"version":5,"rules":[{"domain":"new.example"}]}`)
		}
	}))
	defer source.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s := testServer(t)
	cookie := setup(t, s)
	const path = "/api/custom-rule-sets"
	set := remoteRuleSetTestRequest(t, s, cookie, "POST", path, map[string]any{
		"name": "remote", "remote": map[string]any{"url": source.URL + "/old", "interval_minutes": 1},
	}, 201).Data[0]
	blocked.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.refreshDueRemoteRuleSets(ctx, set.Remote.LastAttemptAt.Add(time.Minute))
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("scheduled refresh never reached the old source")
	}
	remoteRuleSetTestRequest(t, s, cookie, "PUT", path+"/"+set.Tag, map[string]any{
		"name": "remote", "revision": set.Revision, "remote": map[string]any{"url": source.URL + "/new"},
	}, 200)
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("scheduled refresh did not finish")
	}
	saved := s.store.Snapshot().CustomRuleSets[0]
	if saved.Remote.URL != source.URL+"/new" || saved.Remote.IntervalMinutes != 1 ||
		string(saved.Source.Rules[0]["domain"]) != `"new.example"` {
		t.Fatal("the old download overwrote the edited source", saved)
	}
}

func TestRemoteRuleSetSchedulerRefreshesOverdueOnStart(t *testing.T) {
	s := testServer(t)
	data := s.store.Snapshot()
	data.Settings.SubscriptionInterval = 0
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, ngrokRuleSetSource)
	}))
	defer source.Close()
	previous := time.Now().UTC().Add(-2 * time.Minute)
	original, err := storage.ParseCustomRuleSetSource(json.RawMessage(`{"version":5,"rules":[{"domain":"old.example"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	data.CustomRuleSets = []storage.CustomRuleSet{{
		Tag: "remote", Name: "remote", Source: original,
		Remote: &storage.RemoteRuleSet{URL: source.URL, IntervalMinutes: 1, LastAttemptAt: previous, LastSuccessAt: previous},
	}}
	if err := s.store.Replace(data); err != nil {
		t.Fatal(err)
	}
	s.startRemoteRuleSetUpdates()
	defer s.stopRemoteRuleSetUpdates()
	limit := time.NewTimer(3 * time.Second)
	defer limit.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-limit.C:
			t.Fatal("overdue rule set was not refreshed on start")
		case <-ticker.C:
			set := s.store.Snapshot().CustomRuleSets[0]
			if set.Remote.LastSuccessAt.After(previous) && set.Source.Version == 1 {
				return
			}
		}
	}
}
