package desktopui

import (
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// settingsPage is who this is, what its store is doing and the buttons that
// change that, where things are, and Reload. The sheets that change the
// policy — the sign timeout, where the peer channel listens, the tunnel,
// unlocking at login — are phase 8's. The poll redraws it, so it holds no
// text field (decision AF). Call it on the UI goroutine.
func (u *UI) settingsPage(in bridge.InstanceView) fyne.CanvasObject {
	lock := lockOf(in)

	sections := []fyne.CanvasObject{
		kit.Heading("Settings"),
		identityCard(in, lock),
		kit.Section("Identity", "The other machine shows this when you pair. "+
			"They have to match.", selectable(kit.Mono(in.Fingerprint))),
		u.storeSection(lock),
	}

	if len(in.Locations) > 0 {
		sections = append(sections, locationsSection(in.Locations))
	}

	sections = append(sections, u.daemonSection())

	return page(sections...)
}

// identityCard is the instance's face, name and state at the top.
func identityCard(in bridge.InstanceView, lock bridge.LockView) fyne.CanvasObject {
	face := newAvatar(48)
	face.set(in.Fingerprint)

	name := in.Name
	if name == "" {
		name = "This machine"
	}

	state := lock.State
	if state == bridge.StateNotRunning {
		state = "not attached"
	}

	lines := container.New(kit.TightVBox{},
		kit.Subheading(name),
		kit.Muted("This is the machine you are looking at"))

	return kit.Card(nil, container.NewBorder(nil, nil,
		kit.Pad(0, 0, 0, 8, face.obj),
		container.NewCenter(kit.NewPill(state)),
		lines))
}

// storeSection is the store's state with its reason, and the buttons the
// state allows (desktop.LockActionsOf).
func (u *UI) storeSection(lock bridge.LockView) fyne.CanvasObject {
	state := lock.State
	if state == "" {
		state = "unknown"
	}

	if lock.Reason != "" {
		state += " — " + lock.Reason
	}

	rows := []fyne.CanvasObject{kit.Bold(state)}

	actions := desktop.LockActionsOf(lock)
	buttons := container.NewHBox()

	if actions.Lock {
		buttons.Add(widget.NewButton("Lock", func() {
			u.lockStore(false)
		}))
	}

	if actions.Seal {
		seal := widget.NewButton("Seal", func() {
			u.lockStore(true)
		})
		seal.Importance = widget.DangerImportance
		buttons.Add(seal)
	}

	if actions.Unlock {
		unlock := widget.NewButton("Unlock…", u.startUnlock)
		unlock.Importance = widget.HighImportance
		buttons.Add(unlock)
	}

	if len(buttons.Objects) > 0 {
		rows = append(rows, buttons)
	}

	return kit.Section("The store", "Locking suspends approving here without "+
		"forgetting anything, and a paired approver can still answer for this "+
		"machine. Sealing wipes the key from memory: the agent offers nothing "+
		"until it is unlocked.", rows...)
}

// lockStore is the desktop's half of §10's lock verbs, and the same call the
// command line makes. Call it on the UI goroutine.
func (u *UI) lockStore(seal bool) {
	done := "Locked. A paired approver can still answer for this machine."
	if seal {
		done = "Sealed. The key is out of memory until the store is unlocked."
	}

	u.act(done, func() error {
		_, err := u.host.Lock(seal)

		return err
	})
}

// locationsSection lists the paths worth knowing, with a label repeated
// over several paths said once, as the viewer grouped them.
func locationsSection(locations []bridge.LocationView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(locations)*2)
	last := ""

	for _, location := range locations {
		if location.Label != last {
			rows = append(rows, kit.NewGroupLabel(location.Label))
			last = location.Label
		}

		rows = append(rows, selectable(kit.Mono(location.Path)))
	}

	return kit.Section("Where things are", "", rows...)
}

// daemonSection says whose the keys are, and re-reads them.
func (u *UI) daemonSection() fyne.CanvasObject {
	reload := widget.NewButton("Reload the store and the policy", u.reload)

	return kit.Section("The daemon", "This window draws what the daemon says "+
		"and answers for it; the keys, the agent socket and the approval "+
		"engine are its.", container.NewHBox(reload))
}

// reload asks the daemon to read the store and the policy again, and says
// how that went in a toast. Call it on the UI goroutine.
func (u *UI) reload() {
	u.act("The store and the policy were re-read from disk.", func() error {
		if err := u.host.API().Reload(); err != nil {
			return fmt.Errorf("reload the store and the policy: %w", err)
		}

		return nil
	})
}

// selectable makes a label's text selectable, for a fingerprint or a path
// somebody will want to paste somewhere.
func selectable(l *widget.Label) *widget.Label {
	l.Selectable = true

	return l
}
