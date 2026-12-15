package desktopui

import (
	"context"
	"slices"
	"time"

	"connectrpc.com/connect"
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Home as a dashboard (decision CC): what is drawn once per reading, and the
// parts that move between readings without the page being built again — the
// grants' time left, how long ago things happened, the activity feed, and
// sync's time to reconcile. Building the page again for any of those would
// throw away the scroll position every second.

// homeFeedLength is how many decisions the activity feed shows.
const homeFeedLength = 7

// homeTick is how often the clocks on Home move.
const homeTick = time.Second

// homeSyncRetry is how long Home waits before following sync's activity
// again after the stream broke.
const homeSyncRetry = 5 * time.Second

// homeView is Home as drawn. It is used on the UI goroutine, apart from the
// goroutines it starts, which reach it through u.do.
type homeView struct {
	u      *UI
	obj    fyne.CanvasObject
	ctx    context.Context
	cancel context.CancelFunc

	clocks  []*grantClock
	ages    []*ageLabel
	endings []*endedClock
	// uses is each live grant's use count, by grant id, moved in place by
	// setUses: what Home lays out of the grants (desktop.Shape) leaves the
	// uses out, so that a grant being used does not build the page again.
	uses map[string]*widget.Label

	// The feed, and the readings its rows were drawn from.
	feed      *fyne.Container
	feedSet   bool
	feedDrawn []bridge.ActivityView
	feedAges  []*ageLabel
	names     map[string]string

	sync *syncBadge
}

// grantClock is a grant card's time left and its bar.
type grantClock struct {
	label   *widget.Label
	bar     *meter
	created time.Time
	expires time.Time
}

// endedClock is an ended grant's "Expired 20 min ago" (decision CD).
type endedClock struct {
	label   *widget.Label
	at      time.Time
	revoked bool
}

// ageLabel is a time that says how long ago it was.
type ageLabel struct {
	label *widget.Label
	at    time.Time
}

func newHomeView(u *UI) *homeView {
	ctx, cancel := context.WithCancel(u.ctx)

	return &homeView{
		u: u, ctx: ctx, cancel: cancel,
		names: map[string]string{},
		uses:  map[string]*widget.Label{},
	}
}

// start sets the clocks going, and follows sync while the window watches it.
func (h *homeView) start() {
	h.tick()

	go func() {
		t := time.NewTicker(homeTick)
		defer t.Stop()

		for {
			select {
			case <-h.ctx.Done():
				return
			case <-t.C:
				h.u.do(func() {
					if h.ctx.Err() == nil {
						h.tick()
					}
				})
			}
		}
	}()

	if h.sync != nil {
		go h.followSync()
	}
}

// stop ends what start started. The page is gone, or about to be.
func (h *homeView) stop() {
	h.cancel()
}

// tick moves the clocks.
func (h *homeView) tick() {
	now := time.Now()

	for _, c := range h.clocks {
		left := c.expires.Sub(now)

		setText(c.label, desktop.Remaining(left))

		tone := theme.ColorNamePrimary
		importance := widget.HighImportance

		if left < desktop.RemainingSoon {
			tone, importance = theme.ColorNameWarning, widget.WarningImportance
		}

		if c.label.Importance != importance {
			c.label.Importance = importance
			c.label.Refresh()
		}

		c.bar.set(float32(desktop.Left(c.created, c.expires, now)), tone)
	}

	for _, a := range h.ages {
		setText(a.label, desktop.Ago(now.Sub(a.at))+" ago")
	}

	for _, e := range h.endings {
		setText(e.label, desktop.Ended(e.revoked, now.Sub(e.at)))
	}

	for _, a := range h.feedAges {
		setText(a.label, desktop.Ago(now.Sub(a.at)))
	}
}

func setText(l *widget.Label, text string) {
	if l.Text != text {
		l.SetText(text)
	}
}

// setUses moves the live grants' use counts to a reading's.
func (h *homeView) setUses(grants []bridge.GrantSummaryView) {
	for _, grant := range grants {
		if label, ok := h.uses[grant.ID]; ok {
			showUses(label, grant.UseCount)
		}
	}
}

// showUses puts a use count on its label, and hides it while there is none.
func showUses(label *widget.Label, count int) {
	if count == 0 {
		label.Hide()

		return
	}

	setText(label, desktop.UseCount(count))
	label.Show()
}

// setPeople is who the faces belong to: this instance and its peers, by
// fingerprint, for the feed rows whose requester sent no name.
func (h *homeView) setPeople(in bridge.InstanceView) {
	h.names = map[string]string{in.Fingerprint: in.Name}

	for _, p := range in.Peers {
		h.names[p.Fingerprint] = p.Name
	}
}

// nameOf is a machine's name, as this side knows it.
func (h *homeView) nameOf(fingerprint, said string) string {
	if name, ok := h.names[fingerprint]; ok && name != "" {
		return name
	}

	return said
}

// setRecent draws the latest decisions, unless they are the ones drawn.
func (h *homeView) setRecent(recent []bridge.ActivityView) {
	if len(recent) > homeFeedLength {
		recent = recent[:homeFeedLength]
	}

	if h.feed == nil || (h.feedSet && slices.Equal(recent, h.feedDrawn)) {
		return
	}

	h.feedSet = true
	h.feedDrawn = slices.Clone(recent)
	h.feedAges = nil

	if len(recent) == 0 {
		h.feed.Objects = []fyne.CanvasObject{kit.Pad(4, 4, 8, 8, note(desktop.HomeFeedEmpty))}
		h.feed.Refresh()

		return
	}

	rows := make([]fyne.CanvasObject, 0, len(recent))

	for _, item := range recent {
		rows = append(rows, h.feedRow(item))
	}

	h.feed.Objects = []fyne.CanvasObject{kit.Card(nil, rows...)}
	h.feed.Refresh()
	h.tick()
}

// feedRow is one decision: who asked, what, how it went, and how long ago.
// It opens the decision when it has been logged.
func (h *homeView) feedRow(item bridge.ActivityView) fyne.CanvasObject {
	face := newShapedAvatar(feedFace, feedFace*faceRound)
	face.set(item.RequesterFingerprint)

	title := widget.NewLabel(item.Title)
	title.Truncation = fyne.TextTruncateEllipsis

	outcome := widget.NewLabel(desktop.OutcomeWords(item.Outcome))
	outcome.Truncation = fyne.TextTruncateEllipsis
	outcome.SizeName = theme.SizeNameCaptionText
	switch {
	case desktop.Approved(item.Outcome):
		outcome.Importance = widget.SuccessImportance
	case desktop.Denied(item.Outcome):
		outcome.Importance = widget.DangerImportance
	default:
		outcome.Importance = widget.WarningImportance
	}

	age := kit.Muted("")
	age.SizeName = theme.SizeNameCaptionText

	if at, err := time.Parse(time.RFC3339, item.WhenAt); err == nil {
		h.feedAges = append(h.feedAges, &ageLabel{label: age, at: at})
	} else {
		age.SetText(item.When)
	}

	text := container.New(kit.TightVBox{}, title, kit.Pad(-homeTuck, 0, 0, 0, outcome))
	row := container.NewBorder(nil, nil, kit.Pad(0, 0, 0, 2, face.obj), age, text)

	if item.ID == "" {
		return row
	}

	route := desktop.Route{Name: desktop.RouteActivity, ID: item.ID}

	return kit.NewListNavRow(row, func() {
		h.u.navigate(route)
	})
}

// followSync keeps the badge on sync's time to reconcile while Home is up.
func (h *homeView) followSync() {
	s := syncapp.NewBackend(h.u.syncSocket).Session(syncapp.Local)
	q := syncapp.ActivityQuery{Window: localv1.ActivityWindow_ACTIVITY_WINDOW_HOUR}

	for h.ctx.Err() == nil {
		err := s.WatchActivity(h.ctx, q, func(res *localv1.GetSyncActivityResponse) {
			text, live := appui.ReconcileBadge(res.GetReconcile())

			h.u.do(func() {
				if h.ctx.Err() == nil {
					h.sync.set(text, live)
				}
			})
		})
		if h.ctx.Err() != nil {
			return
		}

		// A daemon that keeps no activity has no number to give, and the
		// badge stays away rather than saying so on every Home.
		if connect.CodeOf(err) == connect.CodeUnimplemented {
			return
		}

		select {
		case <-h.ctx.Done():
			return
		case <-time.After(homeSyncRetry):
		}
	}
}

// syncBadge is sync's time to reconcile beside a link to the Sync page. It
// is hidden until there is a number to show.
type syncBadge struct {
	obj  fyne.CanvasObject
	icon *kit.IconView
	text *widget.Label
}

func newSyncBadge(open func()) *syncBadge {
	b := syncBadge{
		icon: kit.NewIconView(kit.IconSync, theme.ColorNamePlaceHolder, 14),
		text: widget.NewLabel(""),
	}

	link := widget.NewLabel(desktop.HomeSyncLink)
	link.Importance = widget.HighImportance

	dot := kit.Muted("·")

	row := container.NewHBox(kit.Pad(0, 0, 10, 0, b.icon), b.text, dot, kit.Pad(0, 0, 0, 6, link))
	frame := container.NewStack(kit.NewSurface(theme.ColorNameBackground, kit.ColorNameBorder, 16), row)

	b.obj = container.NewCenter(kit.NewListNavRow(frame, open))
	b.obj.Hide()

	return &b
}

func (b *syncBadge) set(text string, live bool) {
	if text == "" {
		b.obj.Hide()

		return
	}

	setText(b.text, text)

	if live {
		b.icon.Set(kit.IconSync, theme.ColorNameSuccess)
	} else {
		b.icon.Set(kit.IconSync, theme.ColorNamePlaceHolder)
	}

	b.obj.Show()
}

// meter is a thin bar filled to a share of its width: how much of a grant is
// left. Use it on the UI goroutine.
type meter struct {
	widget.BaseWidget

	share float32
	tone  fyne.ThemeColorName
}

func newMeter() *meter {
	m := meter{share: 1, tone: theme.ColorNamePrimary}
	m.ExtendBaseWidget(&m)

	return &m
}

// set fills the bar to share, from 0 to 1, in a colour.
func (m *meter) set(share float32, tone fyne.ThemeColorName) {
	if m.share == share && m.tone == tone {
		return
	}

	m.share, m.tone = share, tone
	m.Refresh()
}

// meterHeight is how thick a meter is drawn.
const meterHeight = 4

// CreateRenderer implements fyne.Widget.
func (m *meter) CreateRenderer() fyne.WidgetRenderer {
	r := meterRenderer{m: m, track: canvas.NewRectangle(nil), fill: canvas.NewRectangle(nil)}
	r.track.CornerRadius = meterHeight / 2
	r.fill.CornerRadius = meterHeight / 2
	r.Refresh()

	return &r
}

type meterRenderer struct {
	m     *meter
	track *canvas.Rectangle
	fill  *canvas.Rectangle
	size  fyne.Size
}

func (r *meterRenderer) Layout(size fyne.Size) {
	r.size = size
	y := (size.Height - meterHeight) / 2

	r.track.Move(fyne.NewPos(0, y))
	r.track.Resize(fyne.NewSize(size.Width, meterHeight))
	r.fill.Move(fyne.NewPos(0, y))
	r.fill.Resize(fyne.NewSize(size.Width*r.m.share, meterHeight))
}

func (r *meterRenderer) MinSize() fyne.Size {
	return fyne.NewSize(0, meterHeight)
}

func (r *meterRenderer) Refresh() {
	r.track.FillColor = theme.Color(theme.ColorNameSeparator)
	r.fill.FillColor = theme.Color(r.m.tone)
	r.Layout(r.size)
	r.track.Refresh()
	r.fill.Refresh()
}

func (r *meterRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.track, r.fill}
}

func (r *meterRenderer) Destroy() {
	// Nothing to release.
}

// cardGrid lays cards out in columns of one width with a gap between them,
// each row as tall as its tallest card. Fyne's grid spaces its cells by the
// theme's padding, which is a hairline between two framed cards.
type cardGrid struct {
	columns int
	gap     float32
}

// Layout implements fyne.Layout.
func (g *cardGrid) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	width := (size.Width - g.gap*float32(g.columns-1)) / float32(g.columns)
	y := float32(0)

	for start := 0; start < len(objs); start += g.columns {
		row := objs[start:min(start+g.columns, len(objs))]
		height := float32(0)

		for _, o := range row {
			height = max(height, o.MinSize().Height)
		}

		for i, o := range row {
			o.Move(fyne.NewPos(float32(i)*(width+g.gap), y))
			o.Resize(fyne.NewSize(width, height))
		}

		y += height + g.gap
	}
}

// MinSize implements fyne.Layout.
func (g *cardGrid) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var width, height float32

	for start := 0; start < len(objs); start += g.columns {
		row := objs[start:min(start+g.columns, len(objs))]
		rowHeight := float32(0)

		for _, o := range row {
			m := o.MinSize()
			width = max(width, m.Width)
			rowHeight = max(rowHeight, m.Height)
		}

		if start > 0 {
			height += g.gap
		}

		height += rowHeight
	}

	return fyne.NewSize(width*float32(g.columns)+g.gap*float32(g.columns-1), height)
}
