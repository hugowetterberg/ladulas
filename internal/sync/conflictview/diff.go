package conflictview

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

// diffContext is the number of unchanged lines shown around a change.
const diffContext = 3

// maxEditDistance bounds the work of the line diff: two versions further
// apart than this many inserted and deleted lines are shown as one
// replacement.
const maxEditDistance = 1000

// IsBinary reports whether data looks like something other than text: a
// NUL byte, or invalid UTF-8, in its first 8 KiB.
func IsBinary(data []byte) bool {
	head := data[:min(len(data), 8<<10)]

	if bytes.IndexByte(head, 0) >= 0 {
		return true
	}

	// A rune cut off at the end of head is not invalid.
	for range utf8.UTFMax - 1 {
		if len(head) == 0 || utf8.Valid(head) {
			return false
		}

		head = head[:len(head)-1]
	}

	return !utf8.Valid(head)
}

type opKind byte

const (
	opEqual opKind = ' '
	opDel   opKind = '-'
	opIns   opKind = '+'
)

type edit struct {
	kind opKind
	// a and b are the line indexes in the old and new version.
	a, b int
}

// splitLines splits text into lines, keeping the newline on each, so
// that a missing final newline shows in the diff.
func splitLines(s string) []string {
	if s == "" {
		return nil
	}

	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	return lines
}

// UnifiedDiff returns a unified diff from old to new, labelled with the
// two names. It is empty when the texts are equal.
func UnifiedDiff(oldName, oldText, newName, newText string) string {
	a, b := splitLines(oldText), splitLines(newText)
	edits := diffLines(a, b)

	var sb strings.Builder

	fmt.Fprintf(&sb, "--- %s\n+++ %s\n", oldName, newName)

	changed := false

	for i := 0; i < len(edits); {
		// Find the next change.
		for i < len(edits) && edits[i].kind == opEqual {
			i++
		}

		if i == len(edits) {
			break
		}

		changed = true

		start := max(0, i-diffContext)
		end := i

		// Extend the hunk while changes are within 2*context lines.
		for end < len(edits) {
			if edits[end].kind != opEqual {
				end++

				continue
			}

			run := end
			for run < len(edits) && edits[run].kind == opEqual {
				run++
			}

			if run == len(edits) || run-end > 2*diffContext {
				end = min(end+diffContext, len(edits))

				break
			}

			end = run
		}

		writeHunk(&sb, a, b, edits[start:end])

		i = end
	}

	if !changed {
		return ""
	}

	return sb.String()
}

func writeHunk(sb *strings.Builder, a, b []string, hunk []edit) {
	aStart, bStart := -1, -1
	aLen, bLen := 0, 0

	for _, e := range hunk {
		if e.kind != opIns {
			if aStart < 0 {
				aStart = e.a
			}

			aLen++
		}

		if e.kind != opDel {
			if bStart < 0 {
				bStart = e.b
			}

			bLen++
		}
	}

	// An empty side is reported at the line before it, as diff does.
	if aStart < 0 {
		aStart = hunk[0].a - 1
	}

	if bStart < 0 {
		bStart = hunk[0].b - 1
	}

	fmt.Fprintf(sb, "@@ -%s +%s @@\n", hunkRange(aStart, aLen), hunkRange(bStart, bLen))

	for _, e := range hunk {
		line := ""

		switch e.kind {
		case opDel:
			line = a[e.a]
		case opEqual, opIns:
			line = b[e.b]
		}

		sb.WriteByte(byte(e.kind))
		sb.WriteString(line)

		if !strings.HasSuffix(line, "\n") {
			sb.WriteString("\n\\ No newline at end of file\n")
		}
	}
}

func hunkRange(start, n int) string {
	if n == 1 {
		return fmt.Sprint(start + 1)
	}

	return fmt.Sprintf("%d,%d", start+1, n)
}

// diffLines computes a shortest edit script from a to b with Myers'
// algorithm. Beyond maxEditDistance it gives up and replaces everything
// between the common prefix and suffix.
func diffLines(a, b []string) []edit {
	// Common prefix and suffix are cheap and keep the search small.
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}

	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		suf++
	}

	var out []edit

	for i := range pre {
		out = append(out, edit{opEqual, i, i})
	}

	mid := myers(a[pre:len(a)-suf], b[pre:len(b)-suf])
	for _, e := range mid {
		out = append(out, edit{e.kind, e.a + pre, e.b + pre})
	}

	for i := range suf {
		out = append(out, edit{opEqual, len(a) - suf + i, len(b) - suf + i})
	}

	return out
}

func myers(a, b []string) []edit {
	n, m := len(a), len(b)
	if n == 0 && m == 0 {
		return nil
	}

	maxD := min(n+m, maxEditDistance)
	offset := maxD + 1
	v := make([]int, 2*maxD+3)

	var trace [][]int

	found := false

search:
	for d := 0; d <= maxD; d++ {
		trace = append(trace, append([]int(nil), v...))

		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}

			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}

			v[offset+k] = x

			if x >= n && y >= m {
				found = true

				break search
			}
		}
	}

	if !found {
		return replaceAll(n, m)
	}

	// Walk the trace back from (n, m).
	var rev []edit

	x, y := n, m

	for d := len(trace) - 1; d >= 0; d-- {
		vd := trace[d]
		k := x - y

		var prevK int
		if k == -d || (k != d && vd[offset+k-1] < vd[offset+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}

		prevX := vd[offset+prevK]
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			x--
			y--
			rev = append(rev, edit{opEqual, x, y})
		}

		if d > 0 {
			if x == prevX {
				y--
				rev = append(rev, edit{opIns, x, y})
			} else {
				x--
				rev = append(rev, edit{opDel, x, y})
			}
		}
	}

	out := make([]edit, len(rev))
	for i, e := range rev {
		out[len(rev)-1-i] = e
	}

	return out
}

func replaceAll(n, m int) []edit {
	out := make([]edit, 0, n+m)

	for i := range n {
		out = append(out, edit{opDel, i, 0})
	}

	for j := range m {
		out = append(out, edit{opIns, n, j})
	}

	return out
}
