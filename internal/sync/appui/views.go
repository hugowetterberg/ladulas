package appui

import (
	"context"
	"fmt"
	"image/color"
	"strings"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// --- Conflicts -------------------------------------------------------

type conflictsView struct {
	u        *UI
	obj      fyne.CanvasObject
	list     *picker[*localv1.Conflict]
	resolved *widget.Check
	// all mirrors resolved, for loading off the UI goroutine.
	all     atomic.Bool
	header  *widget.Label
	diff    *widget.TextGrid
	buttons []*widget.Button
	names   map[string]string
	detail  *localv1.GetConflictResponse
	// holds lists the git holds (decision BJ), and holdsBox is hidden
	// while there are none.
	holds    *widget.Label
	holdsBox fyne.CanvasObject
}

var (
	diffDel = &widget.CustomTextGridStyle{FGColor: color.NRGBA{R: 0xd0, G: 0x30, B: 0x30, A: 0xff}}
	diffIns = &widget.CustomTextGridStyle{FGColor: color.NRGBA{R: 0x20, G: 0xa0, B: 0x40, A: 0xff}}
)

func newConflictsView(u *UI) *conflictsView {
	v := conflictsView{u: u, header: widget.NewLabel("Select a conflict."), diff: widget.NewTextGrid()}
	v.header.Wrapping = fyne.TextWrapWord

	v.list = newPicker(func(c *localv1.Conflict) string {
		line := fmt.Sprintf("%s/%s — %s", c.GetProject(), c.GetPath(), c.GetReason())
		if c.GetResolved() {
			line += " (resolved)"
		}

		return line
	}, (*localv1.Conflict).GetId, func(c *localv1.Conflict, ok bool) {
		if !ok {
			v.show(nil)

			return
		}

		v.u.Go(func() { v.loadDetail(c.GetId()) })
	})

	v.resolved = widget.NewCheck("Show resolved", func(on bool) {
		v.all.Store(on)
		u.Go(u.Refresh)
	})

	resolve := func(label string, how localv1.ConflictResolution) *widget.Button {
		return widget.NewButton(label, func() {
			c, ok := v.list.Selected()
			if !ok {
				return
			}

			u.act(func(ctx context.Context, s *app.Session) error {
				_, err := s.ResolveConflict(ctx, c.GetId(), how)

				return err //nolint:wrapcheck // described by app.Describe
			})
		})
	}

	v.buttons = []*widget.Button{
		resolve("Keep current", localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_CURRENT),
		resolve("Restore loser", localv1.ConflictResolution_CONFLICT_RESOLUTION_RESTORE_LOSER),
		resolve("Keep both", localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_BOTH),
	}

	for _, b := range v.buttons {
		b.Disable()
	}

	actions := container.NewHBox(v.buttons[0], v.buttons[1], v.buttons[2])
	right := container.NewBorder(v.header, actions, nil, nil, container.NewScroll(v.diff))
	left := container.NewBorder(nil, v.resolved, nil, nil, v.list.List)

	split := container.NewHSplit(left, right)
	split.Offset = 0.35

	v.holds = wrapped("")
	v.holdsBox = pad(0, 12, 0, 0, banner(container.NewVBox(
		bold("Git configuration waiting for approval"),
		muted("An agent machine changed these hooks, config or info files. They are answered on the "+
			"Ladulås approval card, and stay as they are here until somebody approves."),
		v.holds,
	)))
	v.holdsBox.Hide()

	top := container.NewVBox(pad(0, 12, 0, 0, heading("Conflicts")), v.holdsBox)
	v.obj = pad(24, 0, 36, 36, container.NewBorder(top, nil, nil, nil, split))

	return &v
}

func (v *conflictsView) content() fyne.CanvasObject {
	return v.obj
}

func (v *conflictsView) load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error) {
	list, err := s.Conflicts(ctx, v.all.Load())
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	holds, err := s.GitHolds(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	names := snap.names()

	return func() {
		v.names = names
		v.list.set(list)
		v.holds.SetText(holdLines(holds, names))
		showIf(v.holdsBox, len(holds) > 0)
	}, nil
}

// holdLines is the held updates, a line each.
func holdLines(holds []*localv1.GitHold, names map[string]string) string {
	lines := make([]string, 0, len(holds))

	for _, h := range holds {
		what := "changed"
		if h.GetDeleted() {
			what = "deleted"
		}

		line := fmt.Sprintf("%s/%s, %s by %s — %s", h.GetProject(), h.GetPath(), what,
			nameOr(names[h.GetPeer()], shortID(h.GetPeer())), h.GetState())
		if h.GetReason() != "" {
			line += ": " + h.GetReason()
		}

		lines = append(lines, line)
	}

	return strings.Join(lines, "\n")
}

func (v *conflictsView) loadDetail(id string) {
	ctx, cancel := context.WithTimeout(v.u.ctx, callTimeout)
	defer cancel()

	d, err := v.u.session().Conflict(ctx, id)
	if err != nil {
		v.u.say(err)

		return
	}

	v.u.do(func() {
		if c, ok := v.list.Selected(); ok && c.GetId() == id {
			v.show(d)
		}
	})
}

func (v *conflictsView) name(id string) string {
	if n := v.names[id]; n != "" {
		return n
	}

	return shortID(id)
}

func (v *conflictsView) show(d *localv1.GetConflictResponse) {
	v.detail = d

	if d == nil {
		v.header.SetText("Select a conflict.")
		v.diff.SetText("")

		for _, b := range v.buttons {
			b.Disable()
		}

		return
	}

	c := d.GetConflict()

	v.header.SetText(fmt.Sprintf("%s\nIn place: %s, by %s\nLoser: %s, by %s%s",
		d.GetCurrentPath(),
		version(d.GetCurrent()), v.name(c.GetWinnerPeer()),
		version(d.GetLoser()), v.name(c.GetLoserPeer()),
		truncated(d.GetTruncated())))

	text := d.GetDiff()
	if text == "" {
		text = "No text diff: the versions are equal, binary, or not both files."
	}

	v.diff.SetText(strings.TrimSuffix(text, "\n"))

	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "+++"), strings.HasPrefix(line, "---"):
		case strings.HasPrefix(line, "-"):
			v.diff.SetRowStyle(i, diffDel)
		case strings.HasPrefix(line, "+"):
			v.diff.SetRowStyle(i, diffIns)
		}
	}

	for _, b := range v.buttons {
		if c.GetResolved() {
			b.Disable()
		} else {
			b.Enable()
		}
	}

	// Without a kept loser, only keeping the current version makes sense.
	if !c.GetStored() {
		v.buttons[1].Disable()
		v.buttons[2].Disable()
	}
}

func version(v *localv1.ConflictVersion) string {
	if !v.GetExists() {
		if v.GetKind() != "" {
			return v.GetKind() + ", not kept"
		}

		return "none"
	}

	switch v.GetKind() {
	case "symlink":
		return "symlink to " + v.GetSymlinkTarget()
	case "dir":
		return "directory"
	}

	out := fmt.Sprintf("%s, %s", v.GetKind(), size(v.GetSize()))
	if v.GetBinary() {
		out += ", binary"
	}

	return out
}

func truncated(t bool) string {
	if t {
		return "\nOnly the start of the files is compared."
	}

	return ""
}
