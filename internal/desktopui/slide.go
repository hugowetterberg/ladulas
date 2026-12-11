package desktopui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

// The pane's slide: going down a level, the new page comes in from the
// right over the old one, which drifts a little to the left as it is
// covered; coming back up, the page on top leaves to the right and uncovers
// the one under it. It is the iOS navigation push, and it is drawn only
// where a level is walked down — the Rules list into one group's rules —
// since the sidebar's screens are siblings (desktop.SlideOf).

// slideTime is the whole of a slide.
const slideTime = 250 * time.Millisecond

// slideDrift is how far the page underneath moves, as a share of the
// pane's width: enough to read as depth, not so far that it looks like a
// second page leaving.
const slideDrift = 0.3

// clip draws what it holds within its own bounds, so a page that is partly
// off the pane does not paint over the sidebar. Fyne clips a widget whose
// renderer says IsClip.
type clip struct {
	widget.BaseWidget

	content fyne.CanvasObject
}

func newClip(content fyne.CanvasObject) *clip {
	c := &clip{content: content}
	c.ExtendBaseWidget(c)

	return c
}

// CreateRenderer implements fyne.Widget.
func (c *clip) CreateRenderer() fyne.WidgetRenderer {
	return &clipRenderer{c: c}
}

type clipRenderer struct {
	c *clip
}

// IsClip is what makes the driver clip to this widget's bounds.
func (r *clipRenderer) IsClip() {}

func (r *clipRenderer) Layout(size fyne.Size) {
	r.c.content.Move(fyne.NewPos(0, 0))
	r.c.content.Resize(size)
}

func (r *clipRenderer) MinSize() fyne.Size {
	return r.c.content.MinSize()
}

func (r *clipRenderer) Refresh() {
	r.c.content.Refresh()
}

func (r *clipRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.c.content}
}

func (r *clipRenderer) Destroy() {
	// Nothing to release.
}

// slideLayout lays out the two pages of a slide at its progress: under is
// the page being covered or uncovered, over the one moving across it. Both
// are given the whole pane, so neither reflows while it moves.
type slideLayout struct {
	under, over fyne.CanvasObject
	// dir is desktop.SlideIn or desktop.SlideBack, and p the eased
	// progress from 0 to 1.
	dir int
	p   float32
}

// Layout implements fyne.Layout. Whatever else the pane holds, such as the
// shade over the covered page, is given the whole of it.
func (l *slideLayout) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		if o != l.under && o != l.over {
			o.Move(fyne.NewPos(0, 0))
			o.Resize(size)
		}
	}

	w := size.Width

	// How far in the moving page is, 0 off to the right and 1 in place.
	in := l.p
	if l.dir == desktop.SlideBack {
		in = 1 - l.p
	}

	l.over.Move(fyne.NewPos(w*(1-in), 0))
	l.over.Resize(size)

	l.under.Move(fyne.NewPos(-w*slideDrift*in, 0))
	l.under.Resize(size)
}

// MinSize implements fyne.Layout.
func (l *slideLayout) MinSize(_ []fyne.CanvasObject) fyne.Size {
	return l.under.MinSize().Max(l.over.MinSize())
}

// slider runs the pane's slides. Use it on the UI goroutine.
type slider struct {
	pane *fyne.Container
	// animated is false under the test driver, where a page is put in
	// place at once: a test reads the result, not the frames.
	animated bool
	running  *fyne.Animation
	// finish puts the slide's page in place and ends it.
	finish func()
}

// show puts page in the pane, sliding it in the given direction from what
// the pane shows now. A slide still running is finished at once first.
func (s *slider) show(page fyne.CanvasObject, dir int) {
	s.stop()

	old := s.current()

	if !s.animated || dir == desktop.SlideNone || old == nil || s.pane.Size().Width <= 0 {
		s.place(page)

		return
	}

	// The page that moves is opaque, so that the one it crosses does not
	// show through it, and the one underneath is shaded as it is covered.
	under, over := old, page
	if dir == desktop.SlideBack {
		under, over = page, old
	}

	shade := canvas.NewRectangle(withAlpha(theme.Color(theme.ColorNameShadow), 0))
	backing := canvas.NewRectangle(theme.Color(theme.ColorNameBackground))
	moving := container.NewStack(backing, over)

	l := &slideLayout{under: under, over: moving, dir: dir}

	s.pane.Layout = l
	s.pane.Objects = []fyne.CanvasObject{under, shade, moving}
	s.pane.Refresh()

	var anim *fyne.Animation

	s.finish = func() {
		s.finish = nil
		s.running = nil

		s.place(page)
	}

	anim = fyne.NewAnimation(slideTime, func(p float32) {
		if s.running != anim {
			return
		}

		l.p = p

		covered := p
		if dir == desktop.SlideBack {
			covered = 1 - p
		}

		shade.FillColor = withAlpha(theme.Color(theme.ColorNameShadow), uint8(covered*0x30))
		shade.Refresh()

		// Laid out again rather than refreshed: a refresh would redraw
		// both pages, every frame, when only where they are changes.
		l.Layout(s.pane.Objects, s.pane.Size())

		if p >= 1 && s.finish != nil {
			s.finish()
		}
	})
	anim.Curve = fyne.AnimationEaseOut
	s.running = anim

	anim.Start()
}

// stop finishes a slide that is running, putting its page in place.
func (s *slider) stop() {
	if s.running != nil {
		s.running.Stop()
	}

	if s.finish != nil {
		s.finish()
	}
}

// current is the page the pane shows, or nil before there is one.
func (s *slider) current() fyne.CanvasObject {
	if len(s.pane.Objects) != 1 {
		return nil
	}

	return s.pane.Objects[0]
}

// place puts page in the pane with nothing moving.
func (s *slider) place(page fyne.CanvasObject) {
	s.pane.Layout = layout.NewStackLayout()
	s.pane.Objects = []fyne.CanvasObject{page}
	s.pane.Refresh()
}
