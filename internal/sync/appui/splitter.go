package appui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
)

// The sidebar's width at first, its bounds, and the room a page keeps.
const (
	sidebarWidth    = 248
	sidebarMin      = 180
	sidebarMax      = 480
	pageMin         = 360
	prefSidebarSize = "sync-sidebar-width"
	handleWidth     = 9
)

// sideSplit lays out the sidebar and the page with a one-pixel line
// between them, as the design draws it, rather than Fyne's split with its
// broad grip. The line can be dragged; the width is kept in the
// preferences.
type sideSplit struct {
	a        fyne.App
	width    float32
	leading  fyne.CanvasObject
	trailing fyne.CanvasObject
	line     *surface
	handle   *dragHandle
	obj      *fyne.Container
}

func newSideSplit(a fyne.App, leading, trailing fyne.CanvasObject) *sideSplit {
	s := sideSplit{
		a: a, leading: leading, trailing: trailing,
		width: float32(a.Preferences().FloatWithFallback(prefSidebarSize, sidebarWidth)),
		line:  newSurface(colorNameBorder, "", 0),
	}

	s.handle = newDragHandle(&s)
	s.obj = container.New(&s, leading, trailing, s.line, s.handle)

	return &s
}

// Layout implements fyne.Layout.
func (s *sideSplit) Layout(_ []fyne.CanvasObject, size fyne.Size) {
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
func (s *sideSplit) MinSize([]fyne.CanvasObject) fyne.Size {
	l, t := s.leading.MinSize(), s.trailing.MinSize()

	return fyne.NewSize(sidebarMin+1+t.Width, max(l.Height, t.Height))
}

func (s *sideSplit) clamp(w, total float32) float32 {
	w = min(max(w, sidebarMin, s.leading.MinSize().Width), sidebarMax)

	// A small window gives the page priority: the sidebar keeps to about
	// a third of it.
	w = min(w, max(sidebarMin, total/3))

	if room := total - pageMin; w > room {
		w = max(room, sidebarMin)
	}

	return w
}

// dragHandle is the area round the line that drags it.
type dragHandle struct {
	widget.BaseWidget

	s *sideSplit
}

var (
	_ fyne.Draggable     = (*dragHandle)(nil)
	_ desktop.Cursorable = (*dragHandle)(nil)
)

func newDragHandle(s *sideSplit) *dragHandle {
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
	h.s.a.Preferences().SetFloat(prefSidebarSize, float64(h.s.width))
}
