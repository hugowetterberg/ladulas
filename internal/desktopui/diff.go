package desktopui

import (
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The change behind a commit (§5, decision AA).
//
// A header with the diffstat, then one row per file, every one of them shut:
// the list of what was touched is what an approver reads first, and a card
// whose length follows the shape of the change stops showing it. A file
// opens on its hunks, drawn as a monospaced grid coloured per row the way
// sync's conflicts view colours one, inside a horizontal scroll so that a
// long line does not widen the card. What the caps cut short can be fetched
// while the request is waiting.
//
// The rows are desktop.DiffRows': nothing here looks at the first
// character of a line.

// diffChunk is how many rows of one file are drawn at a time. Fyne's
// TextGrid only skips the rows out of sight when it scrolls itself, and a
// grid that scrolls itself inside a card that scrolls is two scrolls under
// one wheel; laid out in full instead, every row is a widget of its own.
// On the test driver a 5,000-line file laid out whole took about 0.3 s to
// lay out and a second and a half to draw, where 500 rows took a few tens
// of milliseconds (docs/planning/fyne-shell.md, Risks). So a file is drawn
// a chunk at a time, with "Show more" under it.
const diffChunk = 500

// The rows' styles, after sync's conflicts view: a row's colour says what
// it is, and its gutter says it too, in words a copy keeps.
var (
	diffAddedStyle   = &widget.CustomTextGridStyle{FGColor: kit.ColorGood}
	diffRemovedStyle = &widget.CustomTextGridStyle{FGColor: kit.ColorBad}
	diffHunkStyle    = &widget.CustomTextGridStyle{
		FGColor:   kit.ColorAccent,
		TextStyle: fyne.TextStyle{Monospace: true, Bold: true},
	}
	diffNoteStyle = &widget.CustomTextGridStyle{FGColor: kit.ColorIdle}
)

var diffStyles = map[string]widget.TextGridStyle{
	desktop.DiffAdded:   diffAddedStyle,
	desktop.DiffRemoved: diffRemovedStyle,
	desktop.DiffHunk:    diffHunkStyle,
	desktop.DiffNote:    diffNoteStyle,
}

// diffView is a diff, drawn. Use it on the UI goroutine.
type diffView struct {
	u  *UI
	id string
	// fetch says the request is waiting, so the machine that asked can be
	// asked for what was cut.
	fetch bool

	obj *fyne.Container

	files []*diffFileView
	// whole fetches the rest of a truncated diff; nil when there is
	// nothing to fetch or nobody to fetch it from.
	whole   *kit.Button
	message *widget.Label
}

func newDiffView(u *UI, id string, diff bridge.DiffView, fetch bool) *diffView {
	v := diffView{u: u, id: id, fetch: fetch, obj: container.NewStack()}

	v.set(diff, false)

	return &v
}

// set draws a diff. fetched says it is the whole diff, fetched by the
// button, so it offers no second fetch and says when even that was cut.
func (v *diffView) set(diff bridge.DiffView, fetched bool) {
	v.files = nil
	v.whole = nil

	v.message = kit.Wrapped("")
	v.message.Importance = widget.DangerImportance
	v.message.Hide()

	var parts []fyne.CanvasObject

	if diff.Error != "" {
		parts = append(parts, kit.Wrapped("The diff was not available: "+diff.Error))
		v.replace(parts)

		return
	}

	summary := []fyne.CanvasObject{kit.Bold(desktop.DiffSummary(&diff))}
	if diff.Range != "" {
		summary = append(summary, kit.Muted(diff.Range))
	}

	parts = append(parts, container.NewHBox(summary...))

	if diff.TruncationNote != "" {
		parts = append(parts, quietText(diff.TruncationNote))
	}

	for _, file := range diff.Files {
		f := newDiffFileView(v, file)
		v.files = append(v.files, f)
		parts = append(parts, f.fold.obj)
	}

	if len(diff.Files) == 0 {
		parts = append(parts, quietText("No files changed."))
	}

	switch {
	case fetched && diff.Truncated:
		parts = append(parts, quietText("Even the full diff was too large to send whole."))
	case diff.Truncated && v.fetch:
		v.whole = kit.NewButton("Fetch the whole diff", kit.ButtonSecondary, v.fetchWhole)
		parts = append(parts, container.NewHBox(v.whole))
	}

	v.replace(append(parts, v.message))
}

func (v *diffView) replace(parts []fyne.CanvasObject) {
	v.obj.Objects = []fyne.CanvasObject{container.NewVBox(parts...)}
	v.obj.Refresh()
}

// fetchWhole asks the machine that asked for the whole diff, and draws it
// in place of the one the caps cut.
func (v *diffView) fetchWhole() {
	button := v.whole

	button.Disable()
	button.SetText("Fetching…")

	v.u.Go(func() {
		full, err := v.u.host.API().Diff(v.id, bridge.DiffBody{})

		v.u.do(func() {
			if err != nil {
				button.Enable()
				button.SetText("Fetch the whole diff")
				v.message.SetText("The rest of the diff could not be fetched: " + err.Error())
				v.message.Show()

				return
			}

			v.set(full, true)
		})
	})
}

// diffFileView is one file's row and, once opened, its hunks.
type diffFileView struct {
	v    *diffView
	file bridge.DiffFileView
	fold *fold
	stat *widget.Label

	// The rest is built when the fold first opens.
	rows    []desktop.DiffRow
	grids   *fyne.Container
	shown   int
	more    *kit.Button
	rest    *kit.Button
	copy    *widget.Button
	message *widget.Label
}

func newDiffFileView(v *diffView, file bridge.DiffFileView) *diffFileView {
	f := diffFileView{v: v, file: file}

	f.stat = kit.Mono(desktop.DiffFileStat(file))
	f.stat.Truncation = fyne.TextTruncateOff

	var right []fyne.CanvasObject

	if file.Status != "" {
		right = append(right, kit.NewPill(file.Status))
	}

	if file.Binary {
		right = append(right, kit.NewPill("binary"))
	}

	if file.ModeChange != "" {
		right = append(right, kit.Muted(file.ModeChange))
	}

	right = append(right, f.stat)

	f.fold = newFold(desktop.FilePath(file), nil, f.build, right...)

	return &f
}

// build is the file opened: its notes, the button that fetches what was
// cut from it, Copy, and the first chunk of its rows.
func (f *diffFileView) build() fyne.CanvasObject {
	f.rows = desktop.DiffRows(f.file)
	f.shown = 0

	parts := []fyne.CanvasObject{}

	for _, note := range desktop.DiffFileNotes(f.file) {
		parts = append(parts, quietText(note))
	}

	var buttons []fyne.CanvasObject

	if f.file.Truncated && f.v.fetch {
		f.rest = kit.NewButton("Fetch the rest", kit.ButtonSecondary, f.fetchRest)
		buttons = append(buttons, f.rest)
	}

	// TextGrid cannot select (Fyne v2.8.4 has no selection on it at all),
	// so the way to get a file's change out is Copy.
	if len(f.rows) > 0 {
		f.copy = widget.NewButtonWithIcon("Copy", theme.ContentCopyIcon(), f.copyRows)
		buttons = append(buttons, f.copy)
	}

	if len(buttons) > 0 {
		parts = append(parts, container.NewHBox(buttons...))
	}

	f.message = kit.Wrapped("")
	f.message.Importance = widget.DangerImportance
	f.message.Hide()

	parts = append(parts, f.message)

	if len(f.rows) > 0 {
		f.grids = container.New(kit.TightVBox{})
		f.more = kit.NewButton("", kit.ButtonSecondary, f.showMore)

		f.showMore()

		parts = append(parts, container.NewHScroll(f.grids), container.NewHBox(f.more))
	}

	return container.NewVBox(parts...)
}

// showMore draws the next chunk of the file's rows.
func (f *diffFileView) showMore() {
	end := min(f.shown+diffChunk, len(f.rows))

	f.grids.Add(diffGrid(f.rows[f.shown:end]))
	f.shown = end

	left := len(f.rows) - f.shown

	f.more.SetText(fmt.Sprintf("Show more (%d more lines)", left))
	kit.ShowIf(f.more, left > 0)
}

// copyRows puts the file's change on the clipboard, all of it, whether it
// is drawn yet or not.
func (f *diffFileView) copyRows() {
	f.v.u.App.Clipboard().SetContent(desktop.DiffText(f.rows))
	f.copy.SetText("Copied")
}

// fetchRest asks the machine that asked for the rest of this file.
func (f *diffFileView) fetchRest() {
	path := desktop.DiffPath(f.file)

	f.rest.Disable()
	f.rest.SetText("Fetching…")

	f.v.u.Go(func() {
		full, err := f.v.u.host.API().Diff(f.v.id, bridge.DiffBody{Path: path})

		f.v.u.do(func() {
			if err != nil {
				f.rest.Enable()
				f.rest.SetText("Fetch the rest")
				f.message.SetText("The rest of this file could not be fetched: " + err.Error())
				f.message.Show()

				return
			}

			file, ok := desktop.DiffFileOf(full, path)
			if !ok {
				f.rest.Enable()
				f.rest.SetText("Fetch the rest")
				f.message.SetText("The machine that asked sent nothing more for this file.")
				f.message.Show()

				return
			}

			f.file = file
			f.stat.SetText(desktop.DiffFileStat(file))
			f.fold.rebuild()
		})
	})
}

// diffGrid draws rows as a monospaced grid, each row coloured by its kind.
func diffGrid(rows []desktop.DiffRow) *widget.TextGrid {
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = row.Text
	}

	grid := widget.NewTextGrid()
	grid.Scroll = fyne.ScrollNone
	grid.SetText(strings.Join(lines, "\n"))

	for i, row := range rows {
		if style, ok := diffStyles[row.Kind]; ok {
			grid.SetRowStyle(i, style)
		}
	}

	return grid
}

// quietText is a muted sentence that wraps.
func quietText(text string) *widget.Label {
	l := kit.Wrapped(text)
	l.Importance = widget.LowImportance

	return l
}
