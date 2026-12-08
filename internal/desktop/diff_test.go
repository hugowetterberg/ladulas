package desktop_test

import (
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// TestDiffRows: a file's hunks become rows with the gutter in front, a
// header before each hunk, and a kind nobody has heard of drawn as context
// rather than trusted to mean something.
func TestDiffRows(t *testing.T) {
	file := bridge.DiffFileView{
		NewPath: "agent/server.go",
		Hunks: []bridge.DiffHunkView{{
			Header: "@@ -1,3 +1,3 @@",
			Lines: []bridge.DiffLineView{
				{Kind: "context", Text: "package agent"},
				{Kind: "removed", Text: "old"},
				{Kind: "added", Text: "new"},
				{Kind: "note", Text: " No newline at end of file"},
				{Kind: "surprise", Text: "odd"},
			},
		}},
	}

	got := desktop.DiffRows(file)
	want := []desktop.DiffRow{
		{Kind: desktop.DiffHunk, Text: "@@ -1,3 +1,3 @@"},
		{Kind: desktop.DiffContext, Text: " package agent"},
		{Kind: desktop.DiffRemoved, Text: "-old"},
		{Kind: desktop.DiffAdded, Text: "+new"},
		{Kind: desktop.DiffNote, Text: "\\ No newline at end of file"},
		{Kind: desktop.DiffContext, Text: " odd"},
	}

	if !slices.Equal(got, want) {
		t.Errorf("the rows are\n%q\nwant\n%q", got, want)
	}

	text := desktop.DiffText(got)
	if text != "@@ -1,3 +1,3 @@\n package agent\n-old\n+new\n\\ No newline at end of file\n odd\n" {
		t.Errorf("the text is %q", text)
	}
}

// TestDiffFileNotes: a file with nothing to show says why.
func TestDiffFileNotes(t *testing.T) {
	for _, tc := range []struct {
		name string
		file bridge.DiffFileView
		want []string
	}{
		{"binary", bridge.DiffFileView{Binary: true},
			[]string{"Binary file; no diff to show."}},
		{"truncated", bridge.DiffFileView{Truncated: true},
			[]string{"This file's diff was cut short to keep the request a readable size."}},
		{"mode only", bridge.DiffFileView{ModeChange: "100644 → 100755"},
			[]string{"No textual change."}},
		{"hunks", bridge.DiffFileView{Hunks: []bridge.DiffHunkView{{Header: "@@"}}}, nil},
	} {
		if got := desktop.DiffFileNotes(tc.file); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q", tc.name, got)
		}
	}

	if got := desktop.DiffFileStat(bridge.DiffFileView{Insertions: 3, Deletions: 1}); got != "+3 −1" {
		t.Errorf("the stat: %q", got)
	}
}

// TestDiffFileOf: the rest of one file is found by its name, the old one
// for a deletion.
func TestDiffFileOf(t *testing.T) {
	diff := bridge.DiffView{Files: []bridge.DiffFileView{
		{NewPath: "a.go", Insertions: 1},
		{OldPath: "gone.go", Deletions: 4},
	}}

	if file, ok := desktop.DiffFileOf(diff, "gone.go"); !ok || file.Deletions != 4 {
		t.Errorf("a deleted file: %+v, %v", file, ok)
	}

	if _, ok := desktop.DiffFileOf(diff, "missing.go"); ok {
		t.Error("a path that is not there was found")
	}

	if got := desktop.DiffPath(bridge.DiffFileView{OldPath: "gone.go"}); got != "gone.go" {
		t.Errorf("a deleted file is asked for as %q", got)
	}
}

// TestDecisionOf: a past decision's block, with the instant preferred over
// the wall clock and empty rows left out.
func TestDecisionOf(t *testing.T) {
	detail := bridge.ActivityDetailView{
		ActivityView: bridge.ActivityView{
			When: "12:04", WhenAt: "2026-12-08T12:04:00Z", Outcome: "approved",
		},
		Decided: "Answered at iPhone",
	}

	got := desktop.DecisionOf(detail)
	want := []desktop.Fact{
		{Label: "Outcome", Value: "approved"},
		{Label: "When", Value: "2026-12-08T12:04:00Z"},
		{Label: "Decided", Value: "Answered at iPhone"},
	}

	if !slices.Equal(got, want) {
		t.Errorf("the decision is %+v", got)
	}

	detail.WhenAt = ""

	if got := desktop.DecisionOf(detail); got[1].Value != "12:04" {
		t.Errorf("without an instant, when is %q", got[1].Value)
	}
}
