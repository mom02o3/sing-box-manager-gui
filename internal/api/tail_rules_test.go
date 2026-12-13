package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/xiaobei/singbox-manager/internal/storage"
)

func TestTailRuleAPISavesMovesAndPreviews(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	data := s.store.Snapshot()
	data.Settings.AutoApply = false
	data.Settings.ImportedPolicy = &storage.ImportedPolicy{
		Final: "DIRECT", Rules: []map[string]any{{"outbound": "DIRECT"}},
	}
	data.RuleGroups = nil
	if err := s.store.Replace(data); err != nil {
		t.Fatal(err)
	}
	makeRule := func(name, placement string) storage.Rule {
		return storage.Rule{Name: name, RuleType: "domain", Values: []string{name + ".example"}, Enabled: true, Outbound: "DIRECT", Placement: placement}
	}
	add := func(name, placement string) storage.Rule {
		t.Helper()
		w := request(s, "POST", "/api/rules", makeRule(name, placement), cookie, "")
		var result struct{ Data storage.Rule }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Data.Placement != placement || result.Data.ID == "" {
			t.Fatalf("create %s: %d %s", name, w.Code, w.Body.String())
		}
		return result.Data
	}
	tailA := add("tail-a", "tail")
	early := add("early", "")
	tailB := add("tail-b", "tail")
	tailC := add("tail-c", "tail")
	if w := request(s, "POST", "/api/rules", makeRule("invalid", "unknown"), cookie, ""); w.Code != http.StatusBadRequest {
		t.Fatal(w.Code, w.Body.String())
	}
	move := func(id string, neighbor string, step int, want int) {
		t.Helper()
		w := request(s, "PUT", "/api/rules/"+id+"/tail-position", map[string]any{"neighbor_id": neighbor, "step": step}, cookie, "")
		if w.Code != want {
			t.Fatalf("move: %d want %d: %s", w.Code, want, w.Body.String())
		}
	}
	move(tailA.ID, tailC.ID, 1, http.StatusConflict) // Not adjacent.
	move(early.ID, tailA.ID, -1, http.StatusConflict)
	move(tailB.ID, tailA.ID, -1, http.StatusOK)       // Skip the ordinary rule between these two.
	move(tailB.ID, tailA.ID, -1, http.StatusConflict) // Already moved.
	early.Placement = "tail"
	if w := request(s, "PUT", "/api/rules/"+early.ID, early, cookie, ""); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	assertRules := func() {
		t.Helper()
		w := request(s, "GET", "/api/rules/overview", nil, cookie, "")
		var result struct {
			Data struct {
				Draft, Applied *routeSummary
			}
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Data.Draft == nil || result.Data.Applied != nil {
			t.Fatalf("preview: %d %s", w.Code, w.Body.String())
		}
		rules := result.Data.Draft.Rules
		want := []string{"tail-b.example", "tail-a.example", "tail-c.example", "early.example"}
		if len(rules) < len(want)+1 || !reflect.DeepEqual(rules[len(rules)-len(want)-1], map[string]any{"outbound": "DIRECT"}) || result.Data.Draft.Final != "DIRECT" {
			t.Fatalf("missing imported catch-all or original final: %s", w.Body.String())
		}
		for i, r := range rules[len(rules)-len(want):] {
			if !reflect.DeepEqual(r["domain"], []any{want[i]}) {
				t.Fatalf("wrong tail order: %s", w.Body.String())
			}
		}
	}
	assertRules()
	stored, err := storage.NewJSONStore(s.store.GetDataDir())
	if err != nil || !reflect.DeepEqual(stored.GetRules(), s.store.GetRules()) {
		t.Fatalf("tail order was not persisted: %v", err)
	}
}
