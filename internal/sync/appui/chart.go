package appui

import (
	"cmp"
	"fmt"
	"image/color"
	"math"
	"slices"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// seriesColors colour the busiest projects of a chart, the busiest
// first; the rest share colorOther. They avoid the status colours, so a
// bar is never read as an alarm.
var (
	seriesColors = []color.Color{
		rgb(0x2457d6), rgb(0x0f9d9a), rgb(0x7c4ddb), rgb(0xd9730d),
		rgb(0xc2255c), rgb(0x5c940d), rgb(0x1c7ed6), rgb(0x8d6e63),
	}
	colorOther = rgb(0x9aa1ab)
)

// The chart's measures.
const (
	chartHeight = 180
	chartAxis   = 56 // room for the value labels on the left
	chartFoot   = 22 // room for the time labels below
	chartTop    = 8
)

// chartSeries is a project as the chart shows it: its colour, and its
// rank among the projects by volume.
type chartSeries struct {
	key   string
	label string
	color color.Color
	rank  int
}

// activityChart draws sync activity as bars, one per interval, stacked
// per project with the busiest on top. Bytes are on a logarithmic scale:
// a bar's height follows the logarithm of its total, and each project
// takes its share of that height. File counts are linear.
type activityChart struct {
	widget.BaseWidget

	data   *localv1.GetSyncActivityResponse
	files  bool
	series map[string]chartSeries
	hover  int
	// only are the series shown, by key, otherKey standing for every
	// project without a colour of its own; empty shows them all.
	only map[string]bool

	onTapped func(i int)
	onHover  func(i int)
}

var (
	_ fyne.Tappable     = (*activityChart)(nil)
	_ desktop.Hoverable = (*activityChart)(nil)
)

func newActivityChart() *activityChart {
	c := activityChart{hover: -1, series: map[string]chartSeries{}}
	c.ExtendBaseWidget(&c)

	return &c
}

func seriesKey(p *localv1.ProjectActivity) string {
	return p.GetFolderId() + "/" + p.GetProject()
}

// otherKey is the legend's "other": the projects without a colour.
const otherKey = "\x00other"

// shown reports whether a project is drawn, as the legend filters.
func (c *activityChart) shown(key string) bool {
	if len(c.only) == 0 || c.only[key] {
		return true
	}

	s, ok := c.series[key]

	return c.only[otherKey] && ok && s.rank >= len(seriesColors)
}

// set shows new data, as bytes or as file counts.
func (c *activityChart) set(data *localv1.GetSyncActivityResponse, files bool) {
	c.data, c.files = data, files
	c.series = rankSeries(data, files)
	c.Refresh()
}

// rankSeries ranks the projects by their volume in the window and gives
// the busiest a colour each.
func rankSeries(data *localv1.GetSyncActivityResponse, files bool) map[string]chartSeries {
	totals := map[string]int64{}
	labels := map[string]string{}

	for _, in := range data.GetIntervals() {
		for _, p := range in.GetProjects() {
			totals[seriesKey(p)] += value(p, files)
			labels[seriesKey(p)] = p.GetProject()
		}
	}

	keys := make([]string, 0, len(totals))
	for k := range totals {
		keys = append(keys, k)
	}

	slices.SortFunc(keys, func(a, b string) int {
		return cmp.Or(cmp.Compare(totals[b], totals[a]), cmp.Compare(a, b))
	})

	out := make(map[string]chartSeries, len(keys))

	for i, k := range keys {
		s := chartSeries{key: k, label: labels[k], color: colorOther, rank: i}
		if i < len(seriesColors) {
			s.color = seriesColors[i]
		}

		out[k] = s
	}

	return out
}

func value(p *localv1.ProjectActivity, files bool) int64 {
	if files {
		return p.GetFiles()
	}

	return p.GetBytes()
}

// legend lists the coloured projects, busiest first, and "other" when
// some share its colour.
func (c *activityChart) legend() []chartSeries {
	list := make([]chartSeries, 0, len(c.series))
	for _, s := range c.series {
		list = append(list, s)
	}

	slices.SortFunc(list, func(a, b chartSeries) int { return a.rank - b.rank })

	if len(list) > len(seriesColors) {
		list = append(list[:len(seriesColors)], chartSeries{key: otherKey, label: "other", color: colorOther})
	}

	return list
}

// bar is the index of the bar under x, or -1.
func (c *activityChart) bar(x float32) int {
	n := len(c.data.GetIntervals())
	if n == 0 {
		return -1
	}

	w := (c.Size().Width - chartAxis) / float32(n)

	i := int((x - chartAxis) / w)
	if x < chartAxis || i < 0 || i >= n {
		return -1
	}

	return i
}

// Tapped implements fyne.Tappable.
func (c *activityChart) Tapped(ev *fyne.PointEvent) {
	if i := c.bar(ev.Position.X); i >= 0 && c.onTapped != nil {
		c.onTapped(i)
	}
}

// MouseIn implements desktop.Hoverable.
func (c *activityChart) MouseIn(ev *desktop.MouseEvent) {
	c.MouseMoved(ev)
}

// MouseMoved implements desktop.Hoverable.
func (c *activityChart) MouseMoved(ev *desktop.MouseEvent) {
	if i := c.bar(ev.Position.X); i != c.hover {
		c.hover = i
		c.Refresh()

		if c.onHover != nil {
			c.onHover(i)
		}
	}
}

// MouseOut implements desktop.Hoverable.
func (c *activityChart) MouseOut() {
	c.hover = -1
	c.Refresh()

	if c.onHover != nil {
		c.onHover(-1)
	}
}

// Cursor implements desktop.Cursorable.
func (c *activityChart) Cursor() desktop.Cursor {
	if c.hover >= 0 {
		return desktop.PointerCursor
	}

	return desktop.DefaultCursor
}

// CreateRenderer implements fyne.Widget.
func (c *activityChart) CreateRenderer() fyne.WidgetRenderer {
	return &chartRenderer{c: c, box: container.NewWithoutLayout()}
}

// chartRenderer draws the chart's objects into box, whose objects it
// replaces on every redraw: the way Fyne expects what a widget draws to
// change. A renderer that changed its own object list in place left the
// bars unpainted under the GL driver.
type chartRenderer struct {
	c    *activityChart
	box  *fyne.Container
	objs []fyne.CanvasObject
	size fyne.Size
}

func (r *chartRenderer) Layout(size fyne.Size) {
	r.box.Resize(size)

	if size != r.size {
		r.size = size
		r.draw()
	}
}

func (r *chartRenderer) MinSize() fyne.Size {
	return fyne.NewSize(chartAxis+120, chartHeight)
}

func (r *chartRenderer) Refresh() {
	r.draw()
	canvas.Refresh(r.c)
}

func (r *chartRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.box}
}

func (r *chartRenderer) Destroy() {}

// scale maps a value to a height in pixels, and lists where the value
// labels go.
type scale struct {
	log      bool
	lo, hi   float64
	height   float32
	ticks    []float64
	tickText func(float64) string
}

func (s scale) y(v float64) float32 {
	if v <= 0 {
		return 0
	}

	if s.log {
		v = max(v, s.lo)

		return float32((math.Log(v)-math.Log(s.lo))/(math.Log(s.hi)-math.Log(s.lo))) * s.height
	}

	return float32(v/s.hi) * s.height
}

// byteScale is logarithmic in powers of 1024, from the power below the
// smallest bar to the power above the largest.
func byteScale(lo, hi int64, height float32) scale {
	s := scale{log: true, height: height, tickText: axisBytes}

	s.lo = 1
	for s.lo*1024 <= float64(max(lo, 1)) {
		s.lo *= 1024
	}

	// A bar of the smallest total stands a little above the axis.
	s.lo /= 4

	s.hi = s.lo * 4096
	for s.hi < float64(hi) {
		s.hi *= 4
	}

	// A line every factor of 32, so that a few show whatever the range.
	for v := float64(1); v <= s.hi; v *= 32 {
		if v > s.lo {
			s.ticks = append(s.ticks, v)
		}
	}

	return s
}

// axisBytes labels a byte count on the axis in the unit that suits, as a
// whole number: 32 B, 1 KiB, 32 MiB, 1 GiB.
func axisBytes(v float64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}

	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}

	return fmt.Sprintf("%.0f %s", v, units[i])
}

// countScale is linear, in steps of 1, 2 or 5 times a power of ten.
func countScale(hi int64, height float32) scale {
	step := 1.0

	for _, m := range []float64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 1e4, 2e4, 5e4, 1e5} {
		step = m
		if float64(hi)/m <= 4 {
			break
		}
	}

	s := scale{height: height, hi: math.Max(step*math.Ceil(float64(max(hi, 1))/step), step)}
	s.tickText = func(v float64) string { return fmt.Sprint(int64(v)) }

	for v := step; v <= s.hi; v += step {
		s.ticks = append(s.ticks, v)
	}

	return s
}

func (r *chartRenderer) draw() {
	c, size := r.c, r.size

	// A new list each time, handed to the box when done.
	r.objs = nil

	defer func() {
		r.box.Objects = r.objs
		r.box.Refresh()
	}()

	intervals := c.data.GetIntervals()
	if len(intervals) == 0 || size.Width <= chartAxis {
		return
	}

	plotH := size.Height - chartFoot - chartTop
	base := chartTop + plotH

	// The totals set the scale.
	var lo, hi int64

	totals := make([]int64, len(intervals))

	for i, in := range intervals {
		for _, p := range in.GetProjects() {
			if c.shown(seriesKey(p)) {
				totals[i] += value(p, c.files)
			}
		}

		if totals[i] > 0 && (lo == 0 || totals[i] < lo) {
			lo = totals[i]
		}

		hi = max(hi, totals[i])
	}

	var sc scale
	if c.files {
		sc = countScale(hi, plotH)
	} else {
		sc = byteScale(lo, hi, plotH)
	}

	muted := theme.Color(theme.ColorNamePlaceHolder)
	grid := theme.Color(theme.ColorNameSeparator)
	captionSize := theme.Size(theme.SizeNameCaptionText)

	// Grid lines and value labels.
	for _, v := range sc.ticks {
		y := base - sc.y(v)

		line := canvas.NewLine(grid)
		line.StrokeWidth = 1
		line.Position1 = fyne.NewPos(chartAxis, y)
		line.Position2 = fyne.NewPos(size.Width, y)

		label := canvas.NewText(sc.tickText(v), muted)
		label.TextSize = captionSize
		label.Alignment = fyne.TextAlignTrailing
		ls := label.MinSize()
		label.Move(fyne.NewPos(0, y-ls.Height/2))
		label.Resize(fyne.NewSize(chartAxis-8, ls.Height))

		r.objs = append(r.objs, line, label)
	}

	axis := canvas.NewLine(theme.Color(colorNameBorder))
	axis.StrokeWidth = 1
	axis.Position1 = fyne.NewPos(chartAxis, base)
	axis.Position2 = fyne.NewPos(size.Width, base)
	r.objs = append(r.objs, axis)

	// Nothing to draw: say so, rather than leave an empty frame.
	if hi == 0 {
		note := canvas.NewText("Nothing synced in this window", muted)
		note.TextSize = theme.TextSize()
		note.Alignment = fyne.TextAlignCenter
		note.Move(fyne.NewPos(chartAxis, chartTop+plotH/2-note.MinSize().Height/2))
		note.Resize(fyne.NewSize(size.Width-chartAxis, note.MinSize().Height))
		r.objs = append(r.objs, note)
	}

	slot := (size.Width - chartAxis) / float32(len(intervals))
	barW := max(slot*0.68, 2)
	labelEvery := max(1, int(math.Ceil(float64(56/slot))))

	for i, in := range intervals {
		x := chartAxis + float32(i)*slot + (slot-barW)/2
		current := i == len(intervals)-1

		if i == c.hover {
			hl := canvas.NewRectangle(theme.Color(theme.ColorNameHover))
			hl.CornerRadius = 4
			hl.Move(fyne.NewPos(chartAxis+float32(i)*slot, chartTop))
			hl.Resize(fyne.NewSize(slot, plotH))
			r.objs = append(r.objs, hl)
		}

		r.objs = append(r.objs, r.stack(in, totals[i], sc, x, barW, base, current)...)

		// Time labels under every few bars, counted from the current one
		// back, and "now" under it.
		if (len(intervals)-1-i)%labelEvery == 0 {
			text := in.GetStart().AsTime().Local().Format("15:04")
			if current {
				text = "now"
			}

			label := canvas.NewText(text, muted)
			label.TextSize = captionSize
			label.Alignment = fyne.TextAlignCenter
			label.Move(fyne.NewPos(chartAxis+float32(i)*slot, base+4))
			label.Resize(fyne.NewSize(slot, label.MinSize().Height))
			r.objs = append(r.objs, label)
		}
	}
}

// stack draws one bar: its projects from the quietest at the bottom to
// the busiest on top, each its share of the bar's height. The current
// interval is drawn lighter, since it is still filling.
func (r *chartRenderer) stack(in *localv1.ActivityInterval, total int64, sc scale,
	x, w, base float32, current bool,
) []fyne.CanvasObject {
	if total <= 0 {
		return nil
	}

	c := r.c
	height := sc.y(float64(total))

	projects := slices.Clone(in.GetProjects())
	slices.SortFunc(projects, func(a, b *localv1.ProjectActivity) int {
		return c.series[seriesKey(b)].rank - c.series[seriesKey(a)].rank
	})

	out := make([]fyne.CanvasObject, 0, len(projects))
	y := base

	for _, p := range projects {
		v := value(p, c.files)
		if v <= 0 || !c.shown(seriesKey(p)) {
			continue
		}

		h := height * float32(v) / float32(total)

		col := c.series[seriesKey(p)].color
		if current {
			col = fade(col)
		}

		seg := canvas.NewRectangle(col)
		seg.Move(fyne.NewPos(x, y-h))
		seg.Resize(fyne.NewSize(w, max(h, 1)))
		out = append(out, seg)

		y -= h
	}

	return out
}

// fade lightens a colour, for the interval still filling.
func fade(c color.Color) color.Color {
	r, g, b, _ := c.RGBA()

	return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: 0xa0} //nolint:gosec // bytes
}
