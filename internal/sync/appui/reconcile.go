package appui

import (
	"fmt"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// reconcileTile shows the time to reconcile: how long a change takes to
// be in place on the other machine, this machine's changes reaching its
// peers, peers' changes reaching it, or both, as the activity panel's
// direction picks. It is one number smoothed over the last minute, over a
// sparkline of the last hour, a bar a minute.
type reconcileTile struct {
	widget.BaseWidget

	data *localv1.ReconcileTime
	dir  localv1.ActivityDirection
}

func newReconcileTile() *reconcileTile {
	t := reconcileTile{}
	t.ExtendBaseWidget(&t)

	return &t
}

func (t *reconcileTile) set(data *localv1.ReconcileTime, dir localv1.ActivityDirection) {
	t.data, t.dir = data, dir
	t.Refresh()
}

// Text is the number shown, or the words in its place, for tests.
func (t *reconcileTile) Text() string {
	text, _ := t.number()
	if text == "" {
		return t.emptyText()
	}

	return text
}

// title names what is timed, the way the panel shows.
func (t *reconcileTile) title() string {
	switch t.dir {
	case localv1.ActivityDirection_ACTIVITY_DIRECTION_INCOMING:
		return "Time to reconcile, incoming"
	case localv1.ActivityDirection_ACTIVITY_DIRECTION_OUTGOING:
		return "Time to reconcile, outgoing"
	case localv1.ActivityDirection_ACTIVITY_DIRECTION_UNSPECIFIED:
	}

	return "Time to reconcile"
}

// emptyText is what the tile says when the hour has nothing to time.
func (t *reconcileTile) emptyText() string {
	switch t.dir {
	case localv1.ActivityDirection_ACTIVITY_DIRECTION_INCOMING:
		return "No changes from peers this hour"
	case localv1.ActivityDirection_ACTIVITY_DIRECTION_OUTGOING:
		return "No local changes this hour"
	case localv1.ActivityDirection_ACTIVITY_DIRECTION_UNSPECIFIED:
	}

	return "No changes this hour"
}

// number is what the tile says in large type, and the caption above it.
func (t *reconcileTile) number() (text, note string) {
	d := t.data

	switch {
	case d == nil:
		return "–", t.title()
	case d.GetSamples() > 0:
		return duration(d.GetCurrentMs()), t.title() + ", last minute"
	}

	// Nothing in the last minute: the latest minute that had changes.
	minutes := d.GetMinuteMs()
	for i := len(minutes) - 1; i >= 0; i-- {
		if minutes[i] >= 0 {
			return duration(minutes[i]), t.title() + ", at " +
				d.GetLast().AsTime().Local().Format("15:04")
		}
	}

	// Said in place of the number, wrapped.
	return "", t.title()
}

// duration formats milliseconds for people, in the unit that suits:
// milliseconds under a second, seconds with a decimal under ten, whole
// seconds under a minute, then minutes and seconds, or hours and minutes.
func duration(ms int64) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%d ms", ms)
	case ms < 9950:
		return fmt.Sprintf("%.1f s", float64(ms)/1000)
	case ms < 59_500:
		return fmt.Sprintf("%d s", (ms+500)/1000)
	}

	s := (ms + 500) / 1000

	if s < 3600 {
		if s%60 == 0 {
			return fmt.Sprintf("%d min", s/60)
		}

		return fmt.Sprintf("%d min %d s", s/60, s%60)
	}

	return fmt.Sprintf("%d h %d min", s/3600, s%3600/60)
}

// CreateRenderer implements fyne.Widget.
func (t *reconcileTile) CreateRenderer() fyne.WidgetRenderer {
	r := tileRenderer{
		t: t, bg: canvas.NewRectangle(nil),
		value: canvas.NewText("", nil), note: canvas.NewText("", nil), empty: widget.NewLabel(""),
		bars: container.NewWithoutLayout(),
	}
	r.value.TextStyle.Bold = true
	r.empty.Wrapping = fyne.TextWrapWord
	r.empty.Importance = widget.LowImportance

	return &r
}

type tileRenderer struct {
	t  *reconcileTile
	bg *canvas.Rectangle
	// bars holds the sparkline's bars, replaced on every redraw.
	bars  *fyne.Container
	value *canvas.Text
	note  *canvas.Text
	// empty says there is nothing to time, in place of the number.
	empty *widget.Label
	size  fyne.Size
}

func (r *tileRenderer) Layout(size fyne.Size) {
	r.size = size
	r.draw()
}

func (r *tileRenderer) MinSize() fyne.Size {
	return fyne.NewSize(200, 72)
}

func (r *tileRenderer) Refresh() {
	r.draw()
	canvas.Refresh(r.t)
}

func (r *tileRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.bg, r.bars, r.value, r.note, r.empty}
}

func (r *tileRenderer) Destroy() {}

func (r *tileRenderer) draw() {
	size := r.size

	r.bg.FillColor = theme.Color(colorNameTint)
	r.bg.CornerRadius = 10
	r.bg.Resize(size)

	// The sparkline: a bar a minute, scaled to the slowest minute, along
	// the bottom of the tile.
	var bars []fyne.CanvasObject

	minutes := r.t.data.GetMinuteMs()

	var top int64
	for _, m := range minutes {
		top = max(top, m)
	}

	if len(minutes) > 0 && top > 0 {
		w := size.Width / float32(len(minutes))
		h := size.Height * 0.62
		c := color.NRGBA{R: 0x24, G: 0x57, B: 0xd6, A: 0x40}

		for i, m := range minutes {
			if m < 0 {
				continue
			}

			bh := max(h*float32(m)/float32(top), 2)
			bar := canvas.NewRectangle(c)
			bar.Move(fyne.NewPos(float32(i)*w+0.5, size.Height-bh))
			bar.Resize(fyne.NewSize(max(w-1, 1), bh))
			bars = append(bars, bar)
		}
	}

	r.bars.Objects = bars
	r.bars.Resize(size)
	r.bars.Refresh()

	text, note := r.t.number()

	r.value.Text = text
	r.value.TextSize = 26
	r.value.Color = theme.Color(theme.ColorNameForeground)

	if r.t.data.GetSamples() == 0 {
		r.value.Color = theme.Color(theme.ColorNamePlaceHolder)
	}

	r.note.Text = note
	r.note.TextSize = theme.Size(theme.SizeNameCaptionText)
	r.note.Color = theme.Color(theme.ColorNamePlaceHolder)

	r.note.Move(fyne.NewPos(14, 10))
	r.note.Resize(r.note.MinSize())
	textY := 10 + r.note.MinSize().Height + 2
	r.value.Move(fyne.NewPos(14, textY))
	r.value.Resize(r.value.MinSize())

	// The words take the number's place, wrapped to the tile; the label's
	// own padding lines its text up with the caption's.
	showIf(r.value, text != "")
	showIf(r.empty, text == "")
	r.empty.SetText(r.t.emptyText())

	pad := theme.InnerPadding()
	r.empty.Move(fyne.NewPos(14-pad, textY-pad))
	r.empty.Resize(fyne.NewSize(max(size.Width-28+2*pad, 0), max(size.Height-textY+pad, 0)))

	r.bg.Refresh()
	r.value.Refresh()
	r.note.Refresh()
}

// ReconcileBadge is the time to reconcile as the window's Home says it,
// beside a link to the Sync page (decision CC): "1.2 s to reconcile" while
// the last minute had changes to time, the latest minute that had some with
// its clock time otherwise, and "No changes this hour" when the hour had
// none. live says the number is the last minute's. Nothing to say yet is
// the empty string.
func ReconcileBadge(d *localv1.ReconcileTime) (text string, live bool) {
	t := reconcileTile{data: d}

	number, _ := t.number()

	switch {
	case d == nil:
		return "", false
	case d.GetSamples() > 0:
		return number + " to reconcile", true
	case number == "":
		return t.emptyText(), false
	}

	return number + " to reconcile at " + d.GetLast().AsTime().Local().Format("15:04"), false
}
