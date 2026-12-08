package api

import (
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	configDiffContext   = 3
	configDiffMaxRows   = 300
	configDiffLineBytes = 512
)

type configDiffLine struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
}

type configDiffRow struct {
	Current   *configDiffLine `json:"current,omitempty"`
	Candidate *configDiffLine `json:"candidate,omitempty"`
	Changed   bool            `json:"changed,omitempty"`
}

type configSplitDiff struct {
	Hunks       [][]configDiffRow `json:"hunks,omitempty"`
	Added       int               `json:"added"`
	Removed     int               `json:"removed"`
	Truncated   bool              `json:"truncated,omitempty"`
	Clipped     bool              `json:"clipped,omitempty"`
	Unavailable string            `json:"unavailable,omitempty"`
}

// An edit replaces removed lines at current with added lines at candidate.
// Both positions are zero-based in their respective files.
type configDiffEdit struct {
	current, candidate int
	removed, added     int
}

func splitConfigDiff(current, candidate string) configSplitDiff {
	var result configSplitDiff
	if current == candidate {
		return result
	}
	var before, after []string
	if current != "" {
		before = strings.Split(current, "\n")
	}
	if candidate != "" {
		after = strings.Split(candidate, "\n")
	}
	edits, ok := configDiffEdits(before, after)
	if !ok {
		result.Unavailable = "too_complex"
		return result
	}
	for _, edit := range edits {
		result.Added += edit.added
		result.Removed += edit.removed
	}

	var rows []configDiffRow
	remaining := configDiffMaxRows
	appendRow := func(old, new int, changed bool) bool {
		if remaining == 0 {
			result.Truncated = true
			return false
		}
		remaining--
		row := configDiffRow{Changed: changed}
		start := 0
		if changed && old >= 0 && new >= 0 && max(len(before[old]), len(after[new])) > configDiffLineBytes {
			// Center the excerpt near the first differing byte, including when
			// a long rule differs only near its end.
			prefix := 0
			for prefix < min(len(before[old]), len(after[new])) && before[old][prefix] == after[new][prefix] {
				prefix++
			}
			start = max(0, prefix-configDiffLineBytes/4)
		}
		if old >= 0 {
			row.Current = result.line(before[old], old+1, start)
		}
		if new >= 0 {
			row.Candidate = result.line(after[new], new+1, start)
		}
		rows = append(rows, row)
		return true
	}
	appendContext := func(old, new, count int) {
		for i := 0; i < count; i++ {
			if !appendRow(old+i, new+i, false) {
				return
			}
		}
	}

	oldEnd, newEnd := 0, 0
	for i, edit := range edits {
		gap := edit.current - oldEnd
		if i == 0 || gap > 2*configDiffContext {
			if i > 0 {
				result.Hunks = append(result.Hunks, rows)
				rows = nil
			}
			context := min(gap, configDiffContext)
			appendContext(edit.current-context, edit.candidate-context, context)
		} else {
			appendContext(oldEnd, newEnd, gap)
		}
		for offset := 0; offset < max(edit.removed, edit.added); offset++ {
			old, new := -1, -1
			if offset < edit.removed {
				old = edit.current + offset
			}
			if offset < edit.added {
				new = edit.candidate + offset
			}
			if !appendRow(old, new, true) {
				break
			}
		}
		oldEnd, newEnd = edit.current+edit.removed, edit.candidate+edit.added
		if i+1 == len(edits) || edits[i+1].current-oldEnd > 2*configDiffContext {
			appendContext(oldEnd, newEnd, min(configDiffContext, len(before)-oldEnd))
		}
		if result.Truncated {
			break
		}
	}
	if len(rows) > 0 {
		result.Hunks = append(result.Hunks, rows)
	}
	return result
}

func (d *configSplitDiff) line(text string, number, start int) *configDiffLine {
	if len(text) <= configDiffLineBytes {
		return &configDiffLine{Number: number, Text: text}
	}
	d.Clipped = true
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	end := min(start+configDiffLineBytes, len(text))
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	excerpt := text[start:end]
	if start > 0 {
		excerpt = "…" + excerpt
	}
	if end < len(text) {
		excerpt += "…"
	}
	return &configDiffLine{Number: number, Text: excerpt}
}

func configDiffEdits(before, after []string) ([]configDiffEdit, bool) {
	prefix := 0
	for prefix < min(len(before), len(after)) && before[prefix] == after[prefix] {
		prefix++
	}
	before, after = before[prefix:], after[prefix:]
	for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
		before, after = before[:len(before)-1], after[:len(after)-1]
	}
	if len(before) == 0 || len(after) == 0 {
		if len(before)+len(after) == 0 {
			return nil, true
		}
		return []configDiffEdit{{prefix, prefix, len(before), len(after)}}, true
	}

	// Myers walks the furthest path on each diagonal for a given edit count.
	// Store the edit trail separately so equal runs don't allocate per line.
	const maxDistance, maxWork = 512, 4_000_000
	type path struct{ current, candidate, step int }
	type step struct {
		configDiffEdit
		previous int
	}
	frontier := make([]path, 2*maxDistance+3)
	steps := []step{{}}
	work := 0
	for distance := 1; distance <= maxDistance; distance++ {
		for diagonal := -distance; diagonal <= distance; diagonal += 2 {
			index := maxDistance + 1 + diagonal
			remove, insert := frontier[index-1], frontier[index+1]
			canRemove := diagonal > -distance && remove.step >= 0 && remove.current < len(before)
			canInsert := diagonal < distance && insert.step >= 0 && insert.candidate < len(after)
			if !canRemove && !canInsert {
				frontier[index].step = -1
				continue
			}
			var next path
			var edit configDiffEdit
			if canInsert && (!canRemove || remove.current < insert.current) {
				next = insert
				edit = configDiffEdit{prefix + next.current, prefix + next.candidate, 0, 1}
				next.candidate++
			} else {
				next = remove
				edit = configDiffEdit{prefix + next.current, prefix + next.candidate, 1, 0}
				next.current++
			}
			steps = append(steps, step{edit, next.step})
			next.step = len(steps) - 1
			for next.current < len(before) && next.candidate < len(after) {
				left, right := before[next.current], after[next.candidate]
				work += 1 + min(len(left), len(right))/1024
				if work > maxWork {
					return nil, false
				}
				if left != right {
					break
				}
				next.current++
				next.candidate++
			}
			frontier[index] = next
			if next.current == len(before) && next.candidate == len(after) {
				trail := make([]configDiffEdit, 0, distance)
				for i := next.step; i > 0; i = steps[i].previous {
					trail = append(trail, steps[i].configDiffEdit)
				}
				slices.Reverse(trail)
				edits := trail[:0]
				for _, edit := range trail {
					if len(edits) > 0 {
						last := &edits[len(edits)-1]
						if last.current+last.removed == edit.current && last.candidate+last.added == edit.candidate {
							last.removed += edit.removed
							last.added += edit.added
							continue
						}
					}
					edits = append(edits, edit)
				}
				return edits, true
			}
		}
	}
	return nil, false
}
