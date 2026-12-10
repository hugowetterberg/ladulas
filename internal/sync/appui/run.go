package appui

import "github.com/hugowetterberg/ladulas/internal/sync/app"

// SetTargetLocal switches the pages to this machine without reloading.
func (u *UI) SetTargetLocal() {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.target = app.Local
}

// UseDo replaces how the pages hand work to the UI goroutine: do runs a
// function there, doWait waits for it too. The window they are mounted in
// passes its own, so that a test serialising that window's work serialises
// these pages' too.
func (u *UI) UseDo(do, doWait func(func())) {
	u.do, u.doWait = do, doWait
}
