package desktopui

import (
	"math"

	"fyne.io/fyne/v2"
)

// Dialogs fit their content.
//
// A popup or a sheet used to be put up at one size whatever it held, so an
// SSH login, which is a title, two facts and a footer, sat in a window
// sized for a commit with its diff, mostly blank. Now the size it was is
// the most it takes: below that it is as tall as what it holds, and past it
// the body scrolls under a footer that stays put. A fold opened or a diff
// fetched grows it again, up to the same limit.

// watchMin holds one object and says when its minimum size changes. The
// canvas lays out again whatever's minimum changed, and a scroll stops that
// at itself, so the object a scroll holds is where growth is seen.
type watchMin struct {
	last    fyne.Size
	changed func()
	laidOut func()
}

// newWatched wraps obj so that changed is called, later and on the UI
// goroutine's own time, whenever its minimum size changes.
func newWatched(obj fyne.CanvasObject, changed func()) *fyne.Container {
	return &fyne.Container{Layout: &watchMin{changed: changed}, Objects: []fyne.CanvasObject{obj}}
}

// newLaidOut wraps obj so that laidOut is called whenever it is laid out,
// which is whenever the window it fills changes size or scale.
func newLaidOut(obj fyne.CanvasObject, laidOut func()) *fyne.Container {
	return &fyne.Container{Layout: &watchMin{laidOut: laidOut}, Objects: []fyne.CanvasObject{obj}}
}

// Layout implements fyne.Layout.
func (w *watchMin) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objects {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(size)
	}

	if w.laidOut != nil {
		w.laidOut()
	}
}

// MinSize implements fyne.Layout.
func (w *watchMin) MinSize(objects []fyne.CanvasObject) fyne.Size {
	var m fyne.Size

	for _, o := range objects {
		if !o.Visible() {
			continue
		}

		m = m.Max(o.MinSize())
	}

	if m != w.last {
		w.last = m

		if w.changed != nil {
			w.changed()
		}
	}

	return m
}

// fitSlack is added to what a dialog holds. A scroll whose viewport is
// exactly its content's height, give or take a fraction of a pixel, still
// draws its bar and its edge shadow, which reads as "there is more".
const fitSlack = 2

// fitHeight is how tall a dialog is: what it holds, no shorter than least
// and no taller than most, in whole pixels.
func fitHeight(natural, least, most float32) float32 {
	return min(max(float32(math.Ceil(float64(natural)))+fitSlack, least), most)
}
