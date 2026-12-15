package desktopui

import (
	"fmt"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// settingsPage is who this is, what its store is doing and the buttons that
// change that, how the window looks, whether it unlocks at login, where the
// peer channel listens and whether it may tunnel, how long a signing request
// waits, what the daemon runs, where things are, and Reload — the settings a
// window may change (decision AS). Each is drawn only on a host that offers
// it, and a tab with nothing in it is not drawn.
//
// It is in tabs rather than one long page: it had grown to a dozen cards
// that went on for three screens, with the store's buttons and the paths to
// its files on the same scroll. The tab on screen is kept across the
// rebuilds an event makes (settingsTab), which would otherwise put the
// reader back on the first one under their pointer.
//
// Events build it again, so it holds no text field (decision AF): the listen
// setting and the signing budget are changed in sheets. Call it on the UI
// goroutine.
func (u *UI) settingsPage(in bridge.InstanceView) fyne.CanvasObject {
	lock := lockOf(in)

	general := []fyne.CanvasObject{
		identityCard(in, lock),
		kit.Section("Identity", "The other machine shows this when you pair. "+
			"They have to match.", selectable(kit.Mono(in.Fingerprint))),
		u.storeSection(lock),
	}

	if in.UnlockAtLogin != nil {
		general = append(general, u.unlockAtLoginCard(*in.UnlockAtLogin))
	}

	general = append(general, u.appearanceCard())

	var network []fyne.CanvasObject

	if in.Listen != nil {
		network = append(network, u.listenCard(*in.Listen))

		if in.Tunnel != nil {
			network = append(network, u.tunnelCard(*in.Tunnel))
		}
	}

	var approvals []fyne.CanvasObject

	if in.Settings != nil {
		approvals = append(approvals, u.signTimeoutCard(*in.Settings), u.announceCard(*in.Settings))
	}

	var system []fyne.CanvasObject

	if len(in.Children) > 0 {
		system = append(system, childrenSection(in.Children))
	}

	if len(in.Locations) > 0 {
		system = append(system, locationsSection(in.Locations))
	}

	system = append(system, u.daemonSection())

	var items []*kit.TabItem

	for _, tab := range []struct {
		name  string
		cards []fyne.CanvasObject
	}{
		{desktop.SettingsGeneralTab, general},
		{desktop.PeerChannelHeading, network},
		{desktop.ApprovalsHeading, approvals},
		{desktop.SettingsSystemTab, system},
	} {
		if len(tab.cards) == 0 {
			continue
		}

		items = append(items, &kit.TabItem{Text: tab.name, Content: kit.PageScroll(cards(tab.cards...))})
	}

	tabs := kit.NewTabs(items...)

	for i, it := range items {
		if it.Text == u.settingsTab {
			tabs.SelectIndex(i)
		}
	}

	tabs.OnSelected = func(it *kit.TabItem) {
		u.settingsTab = it.Text
	}

	return container.NewBorder(kit.Pad(16, 8, kit.PageMargin, kit.PageMargin, kit.Heading("Settings")),
		nil, nil, nil, tabs.Object())
}

// pageCardGap is the room between two cards on a page of them: enough that
// each reads as a card of its own. Stacked with the theme's padding they
// were 4 pixels apart and read as the rows of one long panel.
const pageCardGap = 16

// cards stacks a page's cards with room between them.
func cards(objs ...fyne.CanvasObject) fyne.CanvasObject {
	return container.New(&gapVBox{gap: pageCardGap}, objs...)
}

// appearanceCard is whether the window is light or dark, or follows the
// desktop. The tray is not in it: it sits on the desktop's bar, and follows
// that whatever the window does (barshade.go).
func (u *UI) appearanceCard() fyne.CanvasObject {
	choices := []struct {
		label string
		ap    kit.Appearance
	}{
		{"Automatic", kit.AppearanceAuto},
		{"Light", kit.AppearanceLight},
		{"Dark", kit.AppearanceDark},
	}

	labels := make([]string, len(choices))
	for i, c := range choices {
		labels[i] = c.label
	}

	radio := widget.NewRadioGroup(labels, nil)
	radio.Horizontal = true
	radio.Required = true

	if u.App != nil {
		saved := kit.SavedAppearance(u.App)

		for _, c := range choices {
			if c.ap == saved {
				radio.Selected = c.label
			}
		}
	}

	radio.OnChanged = func(label string) {
		for _, c := range choices {
			if c.label == label {
				u.setAppearance(c.ap)
			}
		}
	}

	return kit.Section("Appearance", "Automatic follows the desktop: its colour "+
		"scheme where it says one, and otherwise whether its theme is a dark one.",
		kit.InsetLeading(radio))
}

// childrenSection is the processes the daemon starts (decision BO): one
// row each, and under a row that is not running what it says, which for a
// blocked one is what to run.
func childrenSection(children []bridge.ChildView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(children))

	for _, c := range children {
		line := fmt.Sprintf("%s — %s", c.Name, c.State)
		if c.Restarts > 0 {
			line += fmt.Sprintf(", started again %d times", c.Restarts)
		}

		rows = append(rows, kit.Bold(line))

		if c.Reason != "" && c.State != "running" {
			rows = append(rows, selectable(kit.Wrapped(c.Reason)))
		}

		if c.LastExit != "" && c.State != "running" {
			rows = append(rows, kit.Muted("Last ended: "+c.LastExit))
		}
	}

	return kit.Section("Sync and the broker", "ladulasd starts these itself and "+
		"starts them again when they end. One that is blocked waits for a person: "+
		"do what it says, then `ladulas child start` it.", rows...)
}

// identityCard is the instance's face, name and state at the top. The face
// is inset by kit.TextInset on every side and the state on its outer side, as
// on a machine's heading card, so both line up with the text of the cards
// below.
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

	lines := container.NewVBox(layout.NewSpacer(), container.New(kit.HeadBody{},
		kit.Subheading(name),
		kit.Muted("This is the machine you are looking at")), layout.NewSpacer())

	inset := kit.TextInset()

	return kit.Card(nil, container.NewBorder(nil, nil,
		kit.Pad(inset, inset, inset, faceGap, face.obj),
		kit.InsetTrailing(container.NewCenter(kit.NewPill(state))),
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
		buttons.Add(kit.NewButton("Lock", kit.ButtonSecondary, func() {
			u.lockStore(false)
		}))
	}

	if actions.Seal {
		buttons.Add(kit.NewButton("Seal", kit.ButtonDanger, func() {
			u.lockStore(true)
		}))
	}

	if actions.Unlock {
		buttons.Add(kit.NewButton("Unlock…", kit.ButtonPrimary, u.startUnlock))
	}

	if len(buttons.Objects) > 0 {
		rows = append(rows, kit.InsetLeading(buttons))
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
	reload := kit.NewButton("Reload the store and the policy", kit.ButtonSecondary, u.reload)

	return kit.Section("The daemon", "This window draws what the daemon says "+
		"and answers for it; the keys, the agent socket and the approval "+
		"engine are its.", buttons(reload))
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

// unlockAtLoginCard is whether the store opens from the platform keychain at
// login (decision I). The note says what enrolling costs before the button
// is pressed: anybody logged in as this user then has an unsealed store. The
// reading the call starts is what draws the new state.
func (u *UI) unlockAtLoginCard(view bridge.UnlockAtLoginView) fyne.CanvasObject {
	var c *toggleCard

	c = newToggleCard(desktop.UnlockAtLoginOf(view), func() {
		c.busy()

		body := desktop.UnlockAtLoginBody(view)

		u.Go(func() {
			_, err := u.host.API().SetUnlockAtLogin(body)
			if err != nil {
				u.do(func() {
					c.fail(err)
				})
			}
		})
	})

	return c.obj
}

// tunnelCard is the tunnel upgrade's switch (decision AX), with the daemon's
// two sentences beside it rather than behind anything: turning it on is a
// public exposure, and the DERP operator learns who pairs with whom and when.
func (u *UI) tunnelCard(view bridge.TunnelView) fyne.CanvasObject {
	var c *toggleCard

	c = newToggleCard(desktop.TunnelOf(view), func() {
		c.busy()

		body := desktop.TunnelBody(view)

		u.Go(func() {
			_, err := u.host.API().SetTunnel(body)
			if err != nil {
				u.do(func() {
					c.fail(err)
				})
			}
		})
	})

	if !desktop.TunnelSwitchable(view) {
		c.button.Disable()
	}

	return c.obj
}

// listenCard is where the peer channel listens (§8): what is bound, what a
// peer is told to dial, and every address the automatic policy passed over
// with why — the half that answers "why can't my other machine reach this
// one".
func (u *UI) listenCard(view bridge.ListenView) fyne.CanvasObject {
	title := kit.Bold(desktop.ListenTitle(view))
	title.Wrapping = fyne.TextWrapWord

	parts := []fyne.CanvasObject{title, note(view.SourceNote), factGrid(desktop.ListenFacts(view))}

	if len(view.Skipped) > 0 {
		parts = append(parts, note(desktop.PassedOverHeading))

		for _, skipped := range view.Skipped {
			parts = append(parts, container.New(kit.TightVBox{},
				kit.Mono(skipped.Address), note(desktop.PassedOver(skipped))))
		}
	}

	change := kit.NewButton(desktop.ListenChange, kit.ButtonSecondary, func() {
		u.openListenSheet(view)
	})

	return panel(append(parts, buttons(change))...)
}

// openListenSheet is the form: the automatic policy, off, or addresses typed
// in, and forgetting a stored setting. The change takes effect at once, and
// the daemon's own sentence is the result and stays on screen, since a bind
// that fell back to the previous addresses is a success as far as the state
// can tell.
func (u *UI) openListenSheet(view bridge.ListenView) {
	u.openSheet(desktop.ListenSheetTitle, func(s *sheet) []fyne.CanvasObject {
		addresses, addressesField := textField(desktop.ListenAddresses,
			desktop.ListenPlaceholder, desktop.ListenTyped(view))
		public := kit.NewCheck(desktop.ListenPublic, nil)
		public.SetChecked(view.AllowPublic)

		said := newSaid()

		auto := kit.NewButton(desktop.ListenAuto, kit.ButtonSecondary, nil)
		off := kit.NewButton(desktop.ListenOff, kit.ButtonSecondary, nil)
		set := kit.NewButton(desktop.ListenSet, kit.ButtonPrimary, nil)
		clear := kit.NewButton(desktop.ListenClear, kit.ButtonSecondary, nil)

		all := []*kit.Button{auto, off, set, clear}

		apply := func(body bridge.ListenBody) {
			for _, b := range all {
				b.Disable()
			}

			setSaid(said, "")

			u.Go(func() {
				change, err := u.host.API().SetListen(body)

				u.do(func() {
					for _, b := range all {
						b.Enable()
					}

					if err != nil {
						setSaid(said, sentence(err.Error()))

						return
					}

					setSaid(said, desktop.ListenSaid(change))
				})
			})
		}

		auto.OnTapped = func() {
			apply(desktop.ListenAutoBody)
		}
		off.OnTapped = func() {
			apply(desktop.ListenOffBody)
		}
		clear.OnTapped = func() {
			apply(desktop.ListenClearBody)
		}
		set.OnTapped = func() {
			body, ok := desktop.ListenSpecBody(addresses.Text, public.Checked)
			if !ok {
				setSaid(said, desktop.ListenNeedsSpec)
				u.focus(addresses)

				return
			}

			apply(body)
		}

		u.focusLater(addresses)

		// Listening on what is typed is what the sheet is mostly for, and
		// its primary; the policy, off and forgetting are the other
		// answers, each beside what it means.
		s.actions(said, kit.PrimaryAction(set, ""))

		return []fyne.CanvasObject{
			note(desktop.ListenSheetNote),
			buttons(auto, off),
			addressesField,
			kit.InsetLeading(public),
			heading(desktop.ListenStored),
			note(desktop.ListenStoredNote(view)),
			buttons(clear),
		}
	})
}

// signTimeoutCard is how long somebody has to answer a signing request
// (decision AJ), as a fact with a button: the clock is in a sheet, where the
// poll cannot reach it.
func (u *UI) signTimeoutCard(settings bridge.SettingsView) fyne.CanvasObject {
	title := kit.Bold(desktop.SignTimeoutTitle(settings))

	change := kit.NewButton(desktop.SignTimeoutChange, kit.ButtonSecondary, func() {
		u.openSignTimeoutSheet(settings)
	})

	parts := []fyne.CanvasObject{title, note(desktop.SignTimeoutNote), buttons(change)}

	if kept := desktop.KeptIn(settings); kept != "" {
		parts = append(parts, note(kept))
	}

	return panel(parts...)
}

// announceCard is whether a request decided without asking raises a
// notification (decision CA). Off by default; the activity list records each
// one either way.
func (u *UI) announceCard(settings bridge.SettingsView) fyne.CanvasObject {
	check := kit.NewCheck(desktop.AnnounceChoice, nil)
	check.SetChecked(settings.AnnounceAutoApprovals)

	check.OnChanged = func(on bool) {
		u.act(desktop.AnnounceDone(on), func() error {
			_, err := u.host.API().SetAnnounce(on)

			return err
		})
	}

	return panel(check, note(desktop.AnnounceNote))
}

// openSignTimeoutSheet asks for the length on a clock, the way a promise is
// asked for — the two are the same question about the same kind of thing.
func (u *UI) openSignTimeoutSheet(settings bridge.SettingsView) {
	clock := desktop.NewSignTimeoutClock(settings)

	u.openSheet(desktop.SignTimeoutSheet, func(s *sheet) []fyne.CanvasObject {
		said := newSaid()

		var picker *clockPicker

		picker = newClockPicker(desktop.SignTimeoutClock, clock, func() {
			picker.busy(true)
			setSaid(said, "")

			body := desktop.SignTimeoutBody(clock)

			u.Go(func() {
				_, err := u.host.API().SetSignTimeout(body)

				u.do(func() {
					if err != nil {
						picker.busy(false)
						setSaid(said, sentence(err.Error()))

						return
					}

					s.close()
				})
			})
		})

		s.actions(said, kit.PrimaryAction(picker.confirm, ""))

		return []fyne.CanvasObject{picker.obj, note(desktop.SignTimeoutSheetNote)}
	})
}
