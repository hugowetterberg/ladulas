package appui

import (
	"context"
	"fmt"
	"image/color"
	"time"

	"connectrpc.com/connect"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// The preferences the activity panel's toggles are kept under.
const (
	prefActivityFiles     = "sync-activity-files"
	prefActivityDay       = "sync-activity-day"
	prefActivityDirection = "sync-activity-direction"
)

// activityRetry is how long the panel waits before following the
// activity again after the stream ended.
const activityRetry = 5 * time.Second

// liveView is a page that follows something while it is on screen.
type liveView interface {
	startLive()
	stopLive()
}

// activityPanel is the sync activity of every project or one: a bar chart
// with toggles for bytes or files, the last hour or day, and which way,
// a line on the bar under the pointer, and a legend. It follows the
// daemon's activity stream while its page is on screen, so the current
// bar grows as files move. A bar lists what moved when clicked. It is
// used on the UI goroutine.
type activityPanel struct {
	u   *UI
	obj fyne.CanvasObject

	chart  *activityChart
	tile   *reconcileTile
	info   *widget.Label
	legend *fyne.Container
	units  *segmented
	span   *segmented
	way    *segmented

	// folderID and project narrow it to one project when set.
	folderID, project string

	data   *localv1.GetSyncActivityResponse
	cancel context.CancelFunc
	// listed is what the last opened bar listed, for tests.
	listed []*localv1.Transfer
	// only are the projects picked in the legend, by series key.
	only map[string]bool
}

func newActivityPanel(u *UI, title string) *activityPanel {
	p := activityPanel{
		u: u, chart: newActivityChart(), tile: newReconcileTile(), info: muted(""),
		// Wraps onto more lines rather than widening the panel.
		legend: container.NewGridWrap(fyne.NewSize(150, 22)),
	}
	p.info.Truncation = fyne.TextTruncateEllipsis

	prefs := u.App.Preferences()

	p.units = newSegmented([]string{"Bytes", "Files"}, boolIndex(prefs.Bool(prefActivityFiles)), func(i int) {
		prefs.SetBool(prefActivityFiles, i == 1)
		p.redraw()
	})
	p.span = newSegmented([]string{"1 h", "24 h"}, boolIndex(prefs.Bool(prefActivityDay)), func(i int) {
		prefs.SetBool(prefActivityDay, i == 1)
		p.restart()
	})
	p.way = newSegmented(wayLabels, prefs.IntWithFallback(prefActivityDirection, 0), func(i int) {
		prefs.SetInt(prefActivityDirection, i)
		p.restart()
	})

	p.chart.onHover = func(int) { p.describe() }
	p.chart.onTapped = p.open

	controls := container.NewHBox(p.units.obj, p.span.obj, p.way.obj)
	head := newAdaptive(false, 8, 0, subheading(title), controls)

	// The time to reconcile is fed from the same stream, but its page
	// puts it in its header.
	p.obj = framed(pad(8, 8, 16, 16, container.NewVBox(head, p.info, p.chart, p.legend)))

	return &p
}

func boolIndex(b bool) int {
	if b {
		return 1
	}

	return 0
}

// wayLabels are the direction toggle's options, and wayDirections what
// each of them asks the daemon for.
var (
	wayLabels     = []string{"Both", "In", "Out"}
	wayDirections = []localv1.ActivityDirection{
		localv1.ActivityDirection_ACTIVITY_DIRECTION_UNSPECIFIED,
		localv1.ActivityDirection_ACTIVITY_DIRECTION_INCOMING,
		localv1.ActivityDirection_ACTIVITY_DIRECTION_OUTGOING,
	}
)

// query is what the panel follows, as its toggles are.
func (p *activityPanel) query() app.ActivityQuery {
	q := app.ActivityQuery{
		Window: localv1.ActivityWindow_ACTIVITY_WINDOW_HOUR, FolderID: p.folderID, Project: p.project,
		Direction: wayDirections[p.way.selected],
	}

	if p.span.selected == 1 {
		q.Window = localv1.ActivityWindow_ACTIVITY_WINDOW_DAY
	}

	return q
}

// setScope narrows the panel to a project, following it afresh if it was
// following something else.
func (p *activityPanel) setScope(folderID, project string) {
	if p.folderID == folderID && p.project == project {
		return
	}

	p.folderID, p.project = folderID, project
	p.data = nil
	p.redraw()

	if p.cancel != nil {
		p.restart()
	}
}

// startLive follows the activity until stopLive.
func (p *activityPanel) startLive() {
	p.stopLive()

	ctx, cancel := context.WithCancel(p.u.ctx)
	p.cancel = cancel

	q, s := p.query(), p.u.session()

	// Not with u.Go: the stream lasts as long as the page is on screen,
	// and Wait waits for what an action started.
	p.u.live.Add(1)

	go func() {
		defer p.u.live.Done()

		for ctx.Err() == nil {
			err := s.WatchActivity(ctx, q, func(res *localv1.GetSyncActivityResponse) {
				p.u.do(func() {
					if ctx.Err() == nil {
						p.data = res
						p.redraw()
					}
				})
			})
			if ctx.Err() != nil {
				return
			}

			if connect.CodeOf(err) == connect.CodeUnimplemented {
				p.u.do(func() { p.info.SetText("This daemon does not record its sync activity.") })

				return
			}

			select {
			case <-ctx.Done():
				return
			case <-time.After(activityRetry):
			}
		}
	}()
}

// stopLive stops following the activity.
func (p *activityPanel) stopLive() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
}

// restart follows the activity again, after a toggle changed what.
func (p *activityPanel) restart() {
	p.data = nil
	p.redraw()
	p.startLive()
}

func (p *activityPanel) redraw() {
	p.chart.set(p.data, p.units.selected == 1)
	p.tile.set(p.data.GetReconcile(), p.query().Direction)
	p.describe()
	p.showLegend()
}

// describe says what the bar under the pointer holds, or, with none,
// what the whole window does.
func (p *activityPanel) describe() {
	intervals := p.data.GetIntervals()
	if len(intervals) == 0 {
		p.info.SetText("Waiting for the daemon…")

		return
	}

	step := time.Duration(p.data.GetStepSeconds()) * time.Second

	var (
		bytes, files int64
		what         string
	)

	if i := p.chart.hover; i >= 0 && i < len(intervals) {
		for _, a := range intervals[i].GetProjects() {
			if !p.chart.shown(seriesKey(a)) {
				continue
			}

			bytes += a.GetBytes()
			files += a.GetFiles()
		}

		start := intervals[i].GetStart().AsTime().Local()
		what = start.Format("15:04") + "–" + start.Add(step).Format("15:04")
	} else {
		for _, in := range intervals {
			for _, a := range in.GetProjects() {
				if !p.chart.shown(seriesKey(a)) {
					continue
				}

				bytes += a.GetBytes()
				files += a.GetFiles()
			}
		}

		what = "Last hour"
		if p.span.selected == 1 {
			what = "Last 24 hours"
		}
	}

	if bytes == 0 {
		p.info.SetText(what + ": nothing moved")

		return
	}

	p.info.SetText(fmt.Sprintf("%s: %s in %s", what, size(bytes), plural(int(files), "file", "files")))
}

// showLegend names the colours, when there is more than one project.
// An entry picks its project: the chart then shows the picked ones only,
// until none is picked.
func (p *activityPanel) showLegend() {
	p.legend.Objects = nil

	if p.project == "" {
		for _, s := range p.chart.legend() {
			key := s.key
			dim := len(p.only) > 0 && !p.only[key]

			p.legend.Add(newLegendItem(s.label, s.color, dim, func() { p.pick(key) }))
		}
	}

	p.legend.Refresh()
}

// pick adds a project to the legend's filter, or takes it out.
func (p *activityPanel) pick(key string) {
	if p.only == nil {
		p.only = map[string]bool{}
	}

	if p.only[key] {
		delete(p.only, key)
	} else {
		p.only[key] = true
	}

	p.chart.only = p.only
	p.redraw()
}

// open lists what moved in a bar's interval.
func (p *activityPanel) open(i int) {
	intervals := p.data.GetIntervals()
	if i < 0 || i >= len(intervals) {
		return
	}

	step := time.Duration(p.data.GetStepSeconds()) * time.Second
	from := intervals[i].GetStart().AsTime()
	to := from.Add(step)
	q, s := p.query(), p.u.session()

	list := container.NewVBox(muted("Loading…"))
	title := fmt.Sprintf("Synced %s–%s", from.Local().Format("15:04"), to.Local().Format("15:04"))

	d := dialog.NewCustom(title, "Close", container.NewVScroll(list), p.u.Window)
	d.Resize(fyne.NewSize(720, 480))
	d.Show()

	p.u.Go(func() {
		ctx, cancel := context.WithTimeout(p.u.ctx, callTimeout)
		defer cancel()

		transfers, err := s.Transfers(ctx, q, from, to)

		p.u.do(func() { p.showTransfers(list, transfers, err) })
	})
}

// showTransfers lists files that moved: which way, the path, the
// project, the peer and the bytes.
func (p *activityPanel) showTransfers(list *fyne.Container, transfers []*localv1.Transfer, err error) {
	if err != nil {
		list.Objects = []fyne.CanvasObject{wrapped(app.Describe(err))}
		list.Refresh()

		return
	}

	p.listed = transfers
	names := p.u.nav.snap.names()
	rows := make([]fyne.CanvasObject, 0, len(transfers))

	for _, t := range transfers {
		if !p.chart.shown(t.GetFolderId() + "/" + t.GetProject()) {
			continue
		}

		icon, way := "arrow-down", "from "
		if t.GetSent() {
			icon, way = "arrow-up", "to "
		}

		peer := names[t.GetPeerId()]
		if peer == "" {
			peer = shortID(t.GetPeerId())
		}

		left := []fyne.CanvasObject{newIconView(icon, theme.ColorNamePlaceHolder, 16), mono(t.GetPath())}
		if p.project == "" {
			left = append(left, muted(t.GetProject()))
		}

		rows = append(rows, row(left, muted(way+peer), widget.NewLabel(size(t.GetBytes()))))
	}

	if len(rows) == 0 {
		rows = append(rows, muted("Nothing moved in this interval."))
	}

	list.Objects = []fyne.CanvasObject{card(nil, rows...)}
	list.Refresh()
}

// segmented is a row of choices of which one is on, drawn as the design's
// segmented control: a tinted track with the chosen one raised.
type segmented struct {
	obj      fyne.CanvasObject
	buttons  []*widget.Button
	selected int
}

func newSegmented(options []string, selected int, changed func(int)) *segmented {
	s := segmented{selected: min(max(selected, 0), len(options)-1)}

	box := container.NewHBox()

	for i, o := range options {
		b := widget.NewButton(o, func() {
			if s.selected == i {
				return
			}

			s.selected = i
			s.style()
			changed(i)
		})
		s.buttons = append(s.buttons, b)
		box.Add(b)
	}

	s.style()
	s.obj = container.NewStack(newSurface(colorNameSidebar, colorNameBorder, 8), pad(1, 1, 1, 1, box))

	return &s
}

func (s *segmented) style() {
	for i, b := range s.buttons {
		want := widget.LowImportance
		if i == s.selected {
			want = widget.MediumImportance
		}

		if b.Importance != want {
			b.Importance = want
			b.Refresh()
		}
	}
}

// legendItem is a legend entry: a swatch and a name on one centre line,
// which picks its project when tapped, and is dimmed while others are
// picked and it is not.
type legendItem struct {
	widget.BaseWidget

	label    string
	color    color.Color
	dim      bool
	onTapped func()
}

var (
	_ fyne.Tappable      = (*legendItem)(nil)
	_ desktop.Cursorable = (*legendItem)(nil)
)

func newLegendItem(label string, c color.Color, dim bool, tapped func()) *legendItem {
	l := legendItem{label: label, color: c, dim: dim, onTapped: tapped}
	l.ExtendBaseWidget(&l)

	return &l
}

// Tapped implements fyne.Tappable.
func (l *legendItem) Tapped(*fyne.PointEvent) {
	if l.onTapped != nil {
		l.onTapped()
	}
}

// Cursor implements desktop.Cursorable.
func (l *legendItem) Cursor() desktop.Cursor {
	return desktop.PointerCursor
}

// CreateRenderer implements fyne.Widget.
func (l *legendItem) CreateRenderer() fyne.WidgetRenderer {
	r := legendRenderer{l: l, swatch: canvas.NewRectangle(nil), text: canvas.NewText(l.label, nil)}
	r.swatch.CornerRadius = 2
	r.Refresh()

	return &r
}

type legendRenderer struct {
	l      *legendItem
	swatch *canvas.Rectangle
	text   *canvas.Text
}

const legendSwatch = 10

func (r *legendRenderer) Layout(size fyne.Size) {
	ts := r.text.MinSize()
	mid := size.Height / 2

	r.swatch.Move(fyne.NewPos(0, mid-legendSwatch/2))
	r.swatch.Resize(fyne.NewSquareSize(legendSwatch))
	r.text.Move(fyne.NewPos(legendSwatch+6, mid-ts.Height/2))
	r.text.Resize(fyne.NewSize(max(size.Width-legendSwatch-6, 0), ts.Height))
}

func (r *legendRenderer) MinSize() fyne.Size {
	return fyne.NewSize(legendSwatch+6+r.text.MinSize().Width, 22)
}

func (r *legendRenderer) Refresh() {
	r.swatch.FillColor = r.l.color
	r.text.Text = r.l.label
	r.text.TextSize = theme.Size(theme.SizeNameCaptionText)
	r.text.Color = theme.Color(theme.ColorNameForeground)

	if r.l.dim {
		cr, cg, cb, _ := r.l.color.RGBA()
		r.swatch.FillColor = color.NRGBA{
			R: uint8(cr >> 8), G: uint8(cg >> 8), B: uint8(cb >> 8), A: 0x40, //nolint:gosec // 16-bit channels to bytes.
		}
		r.text.Color = theme.Color(theme.ColorNamePlaceHolder)
	}

	r.swatch.Refresh()
	r.text.Refresh()
}

func (r *legendRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.swatch, r.text}
}

func (r *legendRenderer) Destroy() {}
