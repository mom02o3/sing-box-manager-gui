package api

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestConfigSplitDiffAlignsChanges(t *testing.T) {
	shared := strings.Repeat("same\n", 12)
	diff := splitConfigDiff("before\nold\n"+shared+"removed\nafter", "before\nnew\nadded\n"+shared+"after")
	if diff.Added != 2 || diff.Removed != 2 || len(diff.Hunks) != 2 || diff.Truncated || diff.Unavailable != "" {
		t.Fatalf("unexpected diff: %+v", diff)
	}
	first, second := diff.Hunks[0], diff.Hunks[1]
	if row := first[1]; !row.Changed || row.Current.Text != "old" || row.Candidate.Text != "new" {
		t.Fatal("replacement was not aligned")
	}
	if row := first[2]; !row.Changed || row.Current != nil || row.Candidate.Number != 3 || row.Candidate.Text != "added" {
		t.Fatal("addition did not have an empty current cell")
	}
	if row := first[3]; row.Changed || row.Current.Number != 3 || row.Candidate.Number != 4 {
		t.Fatal("the insertion shifted subsequent context out of alignment")
	}
	if row := second[3]; !row.Changed || row.Candidate != nil || row.Current.Number != 15 || row.Current.Text != "removed" {
		t.Fatal("deletion did not have an empty candidate cell")
	}
}

func TestConfigSplitDiffOutputBounds(t *testing.T) {
	if diff := splitConfigDiff("same", "same"); len(diff.Hunks) != 0 || diff.Added != 0 || diff.Removed != 0 {
		t.Fatal("identical content produced changes")
	}
	added := configDiffMaxRows + 5
	diff := splitConfigDiff("", strings.Repeat("line\n", added-1)+"last")
	if len(diff.Hunks) != 1 || len(diff.Hunks[0]) != configDiffMaxRows || diff.Added != added || diff.Removed != 0 || !diff.Truncated {
		t.Fatal("large addition was not bounded")
	}
	long := strings.Repeat("🙂中", 5000)
	diff = splitConfigDiff(long+"old", long+"new")
	if !diff.Clipped || len(diff.Hunks) != 1 || len(diff.Hunks[0]) != 1 {
		t.Fatal("long replacement was not clipped")
	}
	for line, suffix := range map[*configDiffLine]string{diff.Hunks[0][0].Current: "old", diff.Hunks[0][0].Candidate: "new"} {
		if !utf8.ValidString(line.Text) || !strings.HasPrefix(line.Text, "…") || !strings.HasSuffix(line.Text, suffix) || len(line.Text) > configDiffLineBytes+len("…") {
			t.Fatal("clipped line lost the actual change or split a character")
		}
	}
	diff = splitConfigDiff(strings.Repeat("old\n", 600)+"old", strings.Repeat("new\n", 600)+"new")
	if diff.Unavailable != "too_complex" || len(diff.Hunks) != 0 {
		t.Fatal("complexity limit returned misleading rows")
	}
}
