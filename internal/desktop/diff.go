package desktop

import (
	"fmt"
	"strings"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The change behind a commit, as rows to draw.
//
// The parsing happened in Go on the far side of the bridge, so what arrives
// is files, hunks and typed lines; what is decided here is only what one
// file looks like as text — the hunk headers, the gutter, the notes a file
// with nothing to show carries — so that a toolkit draws rows it is handed
// and never looks at the first character of anything. The diff is the most
// attacker-influenced thing in the whole prompt, and a renderer with no
// decisions in it has very little to get wrong.

// The kinds of row a file's diff is drawn as.
const (
	DiffHunk    = "hunk"
	DiffAdded   = "added"
	DiffRemoved = "removed"
	DiffContext = "context"
	DiffNote    = "note"
)

// DiffRow is one line of a file's diff: what kind it is, and its text with
// the gutter already in front of it.
type DiffRow struct {
	Kind string
	Text string
}

// gutters are what a line starts with, by kind. ASCII rather than the
// viewer's minus sign, so that what Copy puts on the clipboard is a diff
// another tool can read.
var gutters = map[string]string{
	DiffAdded:   "+",
	DiffRemoved: "-",
	DiffContext: " ",
	DiffNote:    "\\",
}

// DiffRows is a file's hunks as rows: each hunk's header, then its lines.
func DiffRows(file bridge.DiffFileView) []DiffRow {
	var rows []DiffRow

	for _, hunk := range file.Hunks {
		rows = append(rows, DiffRow{Kind: DiffHunk, Text: hunk.Header})

		for _, line := range hunk.Lines {
			kind := line.Kind

			gutter, known := gutters[kind]
			if !known {
				kind, gutter = DiffContext, " "
			}

			rows = append(rows, DiffRow{Kind: kind, Text: gutter + line.Text})
		}
	}

	return rows
}

// DiffText is rows as plain text, one line each, for the clipboard.
func DiffText(rows []DiffRow) string {
	var b strings.Builder

	for _, row := range rows {
		b.WriteString(row.Text)
		b.WriteByte('\n')
	}

	return b.String()
}

// DiffFileStat is a file's counts as one line: "+3 −1".
func DiffFileStat(file bridge.DiffFileView) string {
	return fmt.Sprintf("+%d −%d", file.Insertions, file.Deletions)
}

// DiffFileNotes are the sentences a file carries in place of, or beside,
// its hunks: that it is binary, that it was cut short, that nothing in it
// changed as text.
func DiffFileNotes(file bridge.DiffFileView) []string {
	var notes []string

	if file.Binary {
		notes = append(notes, "Binary file; no diff to show.")
	}

	if file.Truncated {
		notes = append(notes,
			"This file's diff was cut short to keep the request a readable size.")
	}

	if !file.Binary && !file.Truncated && len(file.Hunks) == 0 {
		notes = append(notes, "No textual change.")
	}

	return notes
}

// DiffFileOf picks one file out of a fetched diff, by the path it was asked
// for. A fetch for one path answers with that file; the match is by name
// rather than by position so that an answer carrying more than was asked
// for still puts the right file in the right place.
func DiffFileOf(diff bridge.DiffView, path string) (bridge.DiffFileView, bool) {
	for _, file := range diff.Files {
		if file.NewPath == path || file.OldPath == path {
			return file, true
		}
	}

	return bridge.DiffFileView{}, false
}

// DiffPath is the path to ask for the rest of a file by: the new name, or
// the old one for a file that was deleted.
func DiffPath(file bridge.DiffFileView) string {
	if file.NewPath != "" {
		return file.NewPath
	}

	return file.OldPath
}
