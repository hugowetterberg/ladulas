package kit

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

// The sidebar's width at first, its bounds, and the room a page keeps.
const (
	SidebarWidth = 248
	SidebarMin   = 180
	SidebarMax   = 480
	PageMin      = 360
	handleWidth  = 9
)

// PrefSidebarWidth is the preference the sidebar's width is kept under.
const PrefSidebarWidth = "sidebar-width"

// SideSplit lays out the sidebar and the page with a one-pixel line
// between them, as the design draws it, rather than Fyne's split with
// its broad grip. The line can be dragged; the width is kept in the
// app's preferences.
type SideSplit struct {
	a        fyne.App
	width    float32
	leading  fyne.CanvasObject
	trailing fyne.CanvasObject
	line     *Surface
	handle   *dragHandle
	obj      *fyne.Container
}

var _ fyne.Layout = (*SideSplit)(nil)

// NewSideSplit puts leading, the sidebar, beside trailing, the page, at
// the width kept in a's preferences.
func NewSideSplit(a fyne.App, leading, trailing fyne.CanvasObject) *SideSplit {
	s := SideSplit{
		a: a, leading: leading, trailing: trailing,
		width: float32(a.Preferences().FloatWithFallback(PrefSidebarWidth, SidebarWidth)),
		line:  NewSurface(ColorNameBorder, "", 0),
	}

	s.handle = newDragHandle(&s)
	s.obj = container.New(&s, leading, trailing, s.line, s.handle)

	return &s
}

// Object is what to put in the window.
func (s *SideSplit) Object() fyne.CanvasObject {
	return s.obj
}

// Trailing is the page side.
func (s *SideSplit) Trailing() fyne.CanvasObject {
	return s.trailing
}

// SidebarWidth is the sidebar's width as laid out now.
func (s *SideSplit) SidebarWidth() float32 {
	return s.leading.Size().Width
}

// Drag moves the line by dx, as dragging it does, and keeps the width
// in the preferences. Call it on the UI goroutine.
func (s *SideSplit) Drag(dx float32) {
	s.handle.Dragged(&fyne.DragEvent{Dragged: fyne.Delta{DX: dx}})
	s.handle.DragEnd()
}

// Layout implements fyne.Layout.
func (s *SideSplit) Layout(_ []fyne.CanvasObject, size fyne.Size) {
	w := s.clamp(s.width, size.Width)

	s.leading.Move(fyne.NewPos(0, 0))
	s.leading.Resize(fyne.NewSize(w, size.Height))
	s.line.Move(fyne.NewPos(w, 0))
	s.line.Resize(fyne.NewSize(1, size.Height))
	s.handle.Move(fyne.NewPos(w-handleWidth/2, 0))
	s.handle.Resize(fyne.NewSize(handleWidth, size.Height))
	s.trailing.Move(fyne.NewPos(w+1, 0))
	s.trailing.Resize(fyne.NewSize(size.Width-w-1, size.Height))
}

// MinSize implements fyne.Layout.
func (s *SideSplit) MinSize([]fyne.CanvasObject) fyne.Size {
	l, t := s.leading.MinSize(), s.trailing.MinSize()

	return fyne.NewSize(SidebarMin+1+t.Width, max(l.Height, t.Height))
}

func (s *SideSplit) clamp(w, total float32) float32 {
	w = min(max(w, SidebarMin, s.leading.MinSize().Width), SidebarMax)

	// A small window gives the page priority: the sidebar keeps to about
	// a third of it.
	w = min(w, max(SidebarMin, total/3))

	if room := total - PageMin; w > room {
		w = max(room, SidebarMin)
	}

	return w
}

// dragHandle is the area round the line that drags it.
type dragHandle struct {
	widget.BaseWidget

	s *SideSplit
}

var (
	_ fyne.Draggable     = (*dragHandle)(nil)
	_ desktop.Cursorable = (*dragHandle)(nil)
)

func newDragHandle(s *SideSplit) *dragHandle {
	h := dragHandle{s: s}
	h.ExtendBaseWidget(&h)

	return &h
}

// CreateRenderer implements fyne.Widget; the handle draws nothing.
func (h *dragHandle) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.NewWithoutLayout())
}

// Cursor implements desktop.Cursorable.
func (h *dragHandle) Cursor() desktop.Cursor {
	return desktop.HResizeCursor
}

// Dragged implements fyne.Draggable.
func (h *dragHandle) Dragged(ev *fyne.DragEvent) {
	s := h.s
	s.width = s.clamp(s.width+ev.Dragged.DX, s.obj.Size().Width)
	s.obj.Refresh()
}

// DragEnd implements fyne.Draggable.
func (h *dragHandle) DragEnd() {
	h.s.a.Preferences().SetFloat(PrefSidebarWidth, float64(h.s.width))
}
