package desktopui

import (
	"context"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// qrMinSide is the least the QR is drawn at. A pairing code is read by a
// phone camera held at arm's length, and the symbol is scaled up by whole
// pixels per module from there so that every module stays a sharp square.
const qrMinSide = 240

// pinTextSize is the PIN's size: it is read across a desk.
const pinTextSize = 44

// pairPage is Add a machine: the question a pairing asks (decision AD), and
// the code that answers it — the PIN, the QR, the full code — or, on the
// question's side, the boxes for joining somebody else's and the list of the
// machines on this network showing one (decision AW).
//
// Every decision is desktop.Pairing's; this draws it. The general poll never
// repaints it (desktop.Live): it reads the invitation and the list itself,
// every two seconds while the window is shown, and redraws only the part
// that changed. The question's side holds the page's text fields and is
// built once per visit, so no redraw ever takes away what somebody was
// typing (decision AF). Leaving the page takes the code off display and
// stops the host looking at the network. Use it on the UI goroutine.
type pairPage struct {
	u     *UI
	state *desktop.Pairing

	obj  fyne.CanvasObject
	body *fyne.Container
	// foot holds the footer of the stage on screen: Show a PIN while the
	// question is asked, the way to stop while a PIN is shown.
	foot  *fyne.Container
	frame *fyne.Container

	problem    *widget.Label
	problemBox fyne.CanvasObject

	cancel context.CancelFunc

	// drawn says the body has been drawn for stage.
	drawn bool
	stage desktop.PairStage

	// The question, with joining beside it, built once.
	chooser fyne.CanvasObject
	chosen  string
	intents map[string]*kit.Button
	start   *kit.Button
	// mesh is "bring in my other machines" (decision BV), ticked by default.
	mesh *kit.Check

	nearbyCard fyne.CanvasObject
	nearbyList *fyne.Container
	nearbyRows map[string]*kit.Button
	nearbyForm fyne.CanvasObject
	nearbyPIN  *widget.Entry
	nearbyJoin *kit.Button
	nearbySaid *widget.Label

	joinCode    *widget.Entry
	joinAddress *widget.Entry
	join        *kit.Button
	joinSaid    *widget.Label

	// The invitation, rebuilt when what it shows changes.
	qr       *canvas.Image
	fullCode *readOnlyEntry
	copy     *kit.CopyButton
	stop     *kit.Button
	again    *kit.Button
}

func (u *UI) newPairPage() *pairPage {
	p := pairPage{
		u:     u,
		state: desktop.NewPairing(u.host.API(), u.log),
		body:  container.NewStack(kit.Muted("Asking the daemon…")),
		foot:  container.NewStack(),
	}

	p.problem = kit.Wrapped("")
	p.problem.Importance = widget.DangerImportance
	p.problemBox = p.problem
	p.problemBox.Hide()

	p.frame = container.NewBorder(nil, p.foot, nil, nil, page(kit.Heading("Add a machine"), p.problemBox, p.body))
	p.obj = p.frame

	ctx, cancel := context.WithCancel(u.ctx)
	p.cancel = cancel

	u.Go(p.load)

	go p.run(ctx)

	return &p
}

// load reads whether a code is on display already, and the list, off the UI
// goroutine.
func (p *pairPage) load() {
	err := p.state.Load()
	p.state.RefreshNearby()

	view := p.state.View()

	p.u.do(func() {
		if p.u.pair != p {
			return
		}

		if err != nil {
			p.say(sentence(err.Error()))
		}

		p.draw(view, true)
	})
}

// run reads the invitation and the list every PairInterval while the window
// is shown, until the page is left.
func (p *pairPage) run(ctx context.Context) {
	ticker := time.NewTicker(desktop.PairInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if p.u.shown.Load() {
				p.poll()
			}
		}
	}
}

// poll is one reading: the invitation while one is up, the list while the
// question is. Only what changed is drawn again. Call it off the UI
// goroutine.
func (p *pairPage) poll() {
	changed, err := p.state.Refresh()
	if err != nil {
		p.u.log.Debug("read the pairing code again", "error", err.Error())
	}

	listed := p.state.RefreshNearby()
	view := p.state.View()

	if !changed && !listed {
		return
	}

	p.u.do(func() {
		if p.u.pair != p {
			return
		}

		if changed {
			p.draw(view, true)
		}

		if listed {
			p.drawNearby(view)
		}
	})
}

// leave is the page going away. Call it on the UI goroutine.
func (p *pairPage) leave() {
	p.cancel()
	p.u.Go(p.state.Leave)
}

// say shows what went wrong over the page, or clears it.
func (p *pairPage) say(text string) {
	p.problem.SetText(text)
	kit.ShowIf(p.problemBox, text != "")
}

// draw puts the stage's content in the body: the question, kept from the
// last time it was drawn, or the invitation, built for this reading. force
// rebuilds an invitation whose stage did not change but whose content did.
func (p *pairPage) draw(view desktop.PairingView, force bool) {
	if p.drawn && p.stage == view.Stage && !force {
		return
	}

	if p.drawn && p.stage == view.Stage && view.Stage == desktop.PairChoosing {
		// The question is built once, and nothing about the reading
		// changes it but the list.
		p.drawNearby(view)

		return
	}

	p.drawn = true
	p.stage = view.Stage

	var (
		obj  fyne.CanvasObject
		foot *kit.Footer
	)

	// The footer is this machine's side of the pairing: showing a PIN,
	// and stopping. Joining another machine's is done from the fields it
	// needs, in their own card, and is not the page's to put in a footer.
	switch view.Stage {
	case desktop.PairDisplaying:
		obj = p.displayed(view.Invitation)
		foot = kit.NewFooter(kit.SecondaryAction(p.stop, ""))
	case desktop.PairEnded:
		obj = p.ended(view.Invitation)
		foot = kit.NewFooter(kit.SecondaryAction(p.stop, ""), kit.PrimaryAction(p.again, ""))
	default:
		obj = p.question()
		foot = kit.NewFooter(kit.PrimaryAction(p.start, ""))
		p.drawNearby(view)
	}

	p.body.Objects = []fyne.CanvasObject{obj}
	p.body.Refresh()

	p.foot.Objects = []fyne.CanvasObject{foot.Object()}
	// The footer's height came with it: the frame lays out again, or
	// the page keeps the room the last one had.
	p.frame.Refresh()
}

// question is the question with joining beside it, built the first time it
// is drawn and kept for as long as the page is.
func (p *pairPage) question() fyne.CanvasObject {
	if p.chooser != nil {
		p.start.Enable()

		if p.chosen == "" {
			p.start.Disable()
		}

		return p.chooser
	}

	p.intents = map[string]*kit.Button{}

	p.start = kit.NewButton("Show a PIN", kit.ButtonPrimary, p.invite)
	p.start.Disable()

	rows := make([]fyne.CanvasObject, 0, len(desktop.Intents)+2)

	for _, intent := range desktop.Intents {
		value := intent.Value

		// One of a row of choices: outlined, and drawn chosen once it is.
		b := kit.NewButton(intent.Title, kit.ButtonOption, func() {
			p.choose(value)
		})
		b.Alignment = widget.ButtonAlignLeading

		p.intents[value] = b

		detail := kit.Wrapped(intent.Detail)
		detail.Importance = widget.LowImportance

		rows = append(rows, container.New(kit.TightVBox{}, kit.InsetSides(b), detail))
	}

	p.mesh = kit.NewCheck(desktop.MeshChoice, nil)
	p.mesh.SetChecked(true)

	meshNote := kit.Wrapped(desktop.MeshChoiceNote)
	meshNote.Importance = widget.LowImportance

	rows = append(rows, container.New(kit.TightVBox{}, kit.InsetSides(p.mesh), meshNote))

	note := kit.Wrapped(desktop.IntentNote)
	note.Importance = widget.LowImportance

	rows = append(rows, note)

	p.chooser = container.NewVBox(
		kit.Section("What is this pairing for?", "", rows...),
		kit.Subheading("Or join a machine that is showing a PIN"),
		p.nearbySection(),
		p.joinSection(),
	)

	return p.chooser
}

// choose is an intent picked, which is what allows Show a PIN.
func (p *pairPage) choose(value string) {
	p.chosen = value

	for v, b := range p.intents {
		b.Selected = v == value
		b.Refresh()
	}

	p.start.Enable()
}

// invite puts a PIN on screen for the chosen intent.
func (p *pairPage) invite() {
	intent := p.chosen
	if intent == "" {
		return
	}

	mesh := p.mesh == nil || p.mesh.Checked

	p.start.Disable()
	p.say("")

	p.u.Go(func() {
		err := p.state.Invite(intent, mesh)
		view := p.state.View()

		p.u.do(func() {
			if p.u.pair != p {
				return
			}

			if err != nil {
				p.start.Enable()
				p.say(sentence(err.Error()))

				return
			}

			p.draw(view, true)
		})
	})
}

// nearbySection is the list of machines showing a PIN, with the box for the
// PIN under it once one is picked. The list is redrawn when it changes; the
// box never is.
func (p *pairPage) nearbySection() fyne.CanvasObject {
	p.nearbyList = container.NewVBox()
	p.nearbyRows = map[string]*kit.Button{}

	p.nearbyPIN = widget.NewEntry()
	p.nearbyPIN.SetPlaceHolder("the six digits it is showing")

	p.nearbyJoin = kit.NewButton("Join", kit.ButtonPrimary, p.joinNearby)

	p.nearbySaid = kit.Wrapped("")
	p.nearbySaid.Hide()

	p.nearbyForm = container.NewVBox(
		kit.NewGroupLabel("PIN"), kit.InsetSides(p.nearbyPIN),
		buttons(p.nearbyJoin), p.nearbySaid)
	p.nearbyForm.Hide()

	p.nearbyCard = kit.Section("Nearby", desktop.NearbyNote, p.nearbyList, p.nearbyForm)

	return p.nearbyCard
}

// drawNearby draws the list from a reading: the entries, each marked when
// another claims its name, and the warning that goes with that. A host that
// cannot list loses the card.
func (p *pairPage) drawNearby(view desktop.PairingView) {
	if p.nearbyList == nil {
		return
	}

	if !view.NearbyAvailable {
		p.nearbyCard.Hide()

		return
	}

	kit.ShowIf(p.nearbyForm, view.Picked != nil)

	p.nearbyRows = map[string]*kit.Button{}

	if len(view.Nearby) == 0 {
		empty := kit.Wrapped(desktop.NearbyEmpty)
		empty.Importance = widget.LowImportance

		p.nearbyList.Objects = []fyne.CanvasObject{empty}
		p.nearbyList.Refresh()

		return
	}

	rows := make([]fyne.CanvasObject, 0, len(view.Nearby)+1)

	if view.Duplicates() {
		warn := kit.Wrapped(desktop.DuplicateWarning)
		warn.Importance = widget.WarningImportance
		rows = append(rows, warn)
	}

	for _, entry := range view.Nearby {
		id := entry.ID

		b := kit.NewButton(entry.Name, kit.ButtonOption, func() {
			p.pick(id)
		})
		b.IconName = kit.IconMonitor
		b.Alignment = widget.ButtonAlignLeading
		b.Selected = view.Picked != nil && view.Picked.ID == id

		where := kit.Muted(desktop.Where(entry))
		if entry.Duplicate {
			where.Importance = widget.WarningImportance
		}

		p.nearbyRows[id] = b
		rows = append(rows, container.New(kit.TightVBox{}, kit.InsetSides(b), where))
	}

	p.nearbyList.Objects = rows
	p.nearbyList.Refresh()
}

// pick is a row chosen: the box for its PIN comes up, and Join is one press
// again.
func (p *pairPage) pick(id string) {
	p.state.Pick(id)

	p.nearbySaid.Hide()
	p.nearbyJoin.Enable()

	p.drawNearby(p.state.View())
	p.u.Window.Canvas().Focus(p.nearbyPIN)
}

// joinNearby is Join under the list. One press is one attempt: the button
// stays down after a join that reached the other machine, and comes back
// only for one that did not, or for another pick.
func (p *pairPage) joinNearby() {
	pin := p.nearbyPIN.Text

	p.nearbyJoin.Disable()
	p.nearbySaid.Hide()

	p.u.Go(func() {
		joined, err := p.state.JoinNearby(pin)

		p.u.do(func() {
			p.joinDone(p.nearbyJoin, p.nearbySaid, joined, err)
		})

		p.u.pollNow()
	})
}

// joinSection is the other end of the question: a PIN typed with its
// address, or a full code pasted. It asks nothing about what the pairing is
// for, because the side displaying the code decided (decision AD).
func (p *pairPage) joinSection() fyne.CanvasObject {
	p.joinCode = widget.NewEntry()
	p.joinCode.SetPlaceHolder("the six digits, or the full code")

	p.joinAddress = widget.NewEntry()
	p.joinAddress.SetPlaceHolder("host:port — not needed for a full code")

	p.join = kit.NewButton("Join", kit.ButtonPrimary, p.joinTyped)

	p.joinSaid = kit.Wrapped("")
	p.joinSaid.Hide()

	note := kit.Wrapped(desktop.JoinNote)
	note.Importance = widget.LowImportance

	return kit.Section("By PIN or full code", "",
		container.NewVBox(
			kit.NewGroupLabel("PIN"), kit.InsetSides(p.joinCode),
			kit.NewGroupLabel("Address"), kit.InsetSides(p.joinAddress)),
		note,
		container.NewVBox(buttons(p.join), p.joinSaid))
}

// joinTyped is Join under the boxes. The boxes are left as they were after a
// join that worked: a dial that worked is not a code to spend again.
func (p *pairPage) joinTyped() {
	code, address := p.joinCode.Text, p.joinAddress.Text

	p.join.Disable()
	p.joinSaid.Hide()

	p.u.Go(func() {
		joined, err := p.state.Join(code, address)

		p.u.do(func() {
			p.joinDone(p.join, p.joinSaid, joined, err)
		})

		p.u.pollNow()
	})
}

// joinDone says how a join went. The card that follows is the confirmation
// and arrives the way every request does; this only says to look for it.
func (p *pairPage) joinDone(b *kit.Button, said *widget.Label, joined bridge.JoinView, err error) {
	text := desktop.JoinedSays(joined)

	if err != nil {
		text = sentence(err.Error())
		b.Enable()
	}

	said.SetText(text)
	said.Show()
}

// displayed is the PIN on screen, with the other ways to use it under it.
func (p *pairPage) displayed(view bridge.InvitationView) fyne.CanvasObject {
	// The PIN is canvas text, which keeps no inset of its own as a label
	// does: it is given one to line up with the labels over and under it.
	pinSide := container.NewVBox(
		kit.NewGroupLabel("PIN"),
		kit.InsetLeading(p.pinText(view)),
		kit.Muted(desktop.Expiry(view, time.Local)))

	// The PIN and the QR side by side, because they are the two ways in
	// that a person looks at (decision AE keeps the QR out from behind a
	// disclosure — it is the phone's only path).
	pair := []fyne.CanvasObject{pinSide}

	p.qr = nil

	if view.FullCode != "" {
		img, err := bridge.QRImage(view.FullCode)
		if err != nil {
			p.u.log.Warn("draw the pairing code", "error", err.Error())
		} else {
			p.qr = canvas.NewImageFromImage(img)
			p.qr.ScaleMode = canvas.ImageScalePixels
			p.qr.FillMode = canvas.ImageFillContain

			side := qrSide(img.Bounds().Dx())
			p.qr.SetMinSize(fyne.NewSize(side, side))

			pair = append(pair, container.NewVBox(p.qr, kit.Muted("Scan it in the Ladulås app.")))
		}
	}

	rows := []fyne.CanvasObject{container.NewHBox(pair...)}

	// Whether a machine looking for this one will find it in its list
	// (decision AW), and whether the full code reaches it from another
	// network (decision AZ), in the core's words.
	if view.Announcement != "" {
		rows = append(rows, kit.Wrapped(view.Announcement))
	}

	if view.OffNetwork != "" {
		rows = append(rows, kit.Wrapped(view.OffNetwork))
	}

	full := view.FullCode

	p.fullCode = newReadOnlyEntry(full)
	// It says it copied where it was clicked, not in a toast.
	p.copy = p.u.copyButton(func() {
		p.u.App.Clipboard().SetContent(full)
	})

	fullNote := kit.Wrapped(desktop.FullCodeNote)
	fullNote.Importance = widget.LowImportance

	rows = append(rows, container.NewVBox(fullNote,
		container.NewBorder(nil, nil, nil,
			kit.InsetTrailing(container.NewVBox(p.copy)), kit.InsetLeading(p.fullCode))))

	// The ten characters, for one release, for the one kind of machine
	// that still needs them (decision AV).
	if view.Code != "" && view.PIN != "" {
		rows = append(rows, container.New(kit.TightVBox{},
			kit.NewGroupLabel(desktop.OlderCodeLabel), selectable(kit.Mono(view.Code))))
	}

	sections := []fyne.CanvasObject{
		kit.Card(nil, rows...),
		kit.Section(desktop.JoinsAs(view), desktop.CompareNote),
	}

	if len(view.Attempts) > 0 {
		sections = append(sections, attemptsSection(view.Attempts))
	}

	sections = append(sections, terminalSection(view))

	if len(view.Addresses) > 1 {
		addresses := make([]fyne.CanvasObject, 0, len(view.Addresses))
		for _, address := range view.Addresses {
			addresses = append(addresses, selectable(kit.Mono(address)))
		}

		sections = append(sections, kit.Section("This machine is reachable at", "", addresses...))
	}

	p.stop = kit.NewButton("Stop showing this PIN", kit.ButtonSecondary, p.stopShowing)

	return container.NewVBox(sections...)
}

// pinText is the PIN in its two groups, large and monospaced.
func (p *pairPage) pinText(view bridge.InvitationView) fyne.CanvasObject {
	groups := desktop.PINGroups(view)
	objs := make([]fyne.CanvasObject, 0, len(groups))

	for _, group := range groups {
		text := canvas.NewText(group, theme.Color(theme.ColorNameForeground))
		text.TextSize = pinTextSize
		text.TextStyle = fyne.TextStyle{Monospace: true, Bold: true}

		objs = append(objs, text)
	}

	return container.NewHBox(objs...)
}

// stopShowing takes the code off display. A code that could not be
// withdrawn is one still on offer, and the button says so.
func (p *pairPage) stopShowing() {
	p.stop.Disable()

	p.u.Go(func() {
		err := p.state.Stop()
		view := p.state.View()

		p.u.do(func() {
			if p.u.pair != p {
				return
			}

			if err != nil {
				p.stop.SetText(desktop.StillOnOffer)
				p.stop.Enable()

				return
			}

			p.draw(view, true)
		})
	})
}

// ended is a code withdrawn because its attempts were spent (decision AV).
// It says so rather than closing quietly, and the way on is a new PIN for
// the same pairing.
func (p *pairPage) ended(view bridge.InvitationView) fyne.CanvasObject {
	warn := kit.Wrapped(view.Ended)
	warn.Importance = widget.WarningImportance
	warn.TextStyle.Bold = true

	rows := []fyne.CanvasObject{warn}

	for _, attempt := range view.Attempts {
		rows = append(rows, kit.Mono(desktop.AttemptLine(attempt, time.Local)))
	}

	p.again = kit.NewButton("Show a new PIN", kit.ButtonPrimary, func() {
		p.again.Disable()

		p.u.Go(func() {
			err := p.state.Again()
			next := p.state.View()

			p.u.do(func() {
				if p.u.pair != p {
					return
				}

				if err != nil {
					p.again.Enable()
					p.say(sentence(err.Error()))

					return
				}

				p.draw(next, true)
			})
		})
	})
	p.stop = kit.NewButton("Stop", kit.ButtonSecondary, func() {
		p.u.Go(func() {
			err := p.state.Stop()
			if err != nil {
				p.u.log.Warn("take the spent code off display", "error", err.Error())
			}

			next := p.state.View()

			p.u.do(func() {
				if p.u.pair != p {
					return
				}

				// Whichever way it went, the code is spent: the
				// question is what comes next.
				next.Stage = desktop.PairChoosing
				p.draw(next, true)
			})
		})
	})

	return kit.Card(nil, rows...)
}

// attemptsSection is the failed attempts at a PIN on display, with where
// each came from.
func attemptsSection(attempts []bridge.PairingAttemptView) fyne.CanvasObject {
	warn := kit.Wrapped(desktop.AttemptsWarning)
	warn.Importance = widget.WarningImportance

	rows := []fyne.CanvasObject{warn}

	for _, attempt := range attempts {
		rows = append(rows, kit.Mono(desktop.AttemptLine(attempt, time.Local)))
	}

	return kit.Section(titled("Failed attempts", len(attempts)), "", rows...)
}

// terminalSection is the same pairing from a terminal on the other machine.
func terminalSection(view bridge.InvitationView) fyne.CanvasObject {
	note := func(text string) fyne.CanvasObject {
		l := kit.Wrapped(text)
		l.Importance = widget.LowImportance

		return l
	}

	rows := []fyne.CanvasObject{
		container.New(kit.TightVBox{},
			selectable(kit.Mono(desktop.TerminalJoin)), note(desktop.TerminalJoinNote)),
	}

	if view.Join != "" {
		rows = append(rows, container.New(kit.TightVBox{},
			selectable(kit.Mono(view.Join)), note(desktop.TerminalAddressNote)))
	}

	if view.OlderJoin != "" {
		rows = append(rows, container.New(kit.TightVBox{},
			selectable(kit.Mono(view.OlderJoin)), note(desktop.TerminalOlderNote)))
	}

	return kit.Section("From a terminal", "", rows...)
}

// qrSide is the side the QR is drawn at: the least whole number of pixels
// per module that reaches qrMinSide, so that nearest-neighbour scaling draws
// every module the same size.
func qrSide(modules int) float32 {
	if modules <= 0 {
		return qrMinSide
	}

	scale := (qrMinSide + modules - 1) / modules

	return float32(scale * modules)
}

// readOnlyEntry is an entry that can be selected and copied from and not
// typed into: the full code, which somebody selects a part of as often as
// they press Copy.
type readOnlyEntry struct {
	widget.Entry

	text string
}

func newReadOnlyEntry(text string) *readOnlyEntry {
	e := &readOnlyEntry{text: text}
	e.MultiLine = true
	e.Wrapping = fyne.TextWrapBreak
	e.TextStyle = fyne.TextStyle{Monospace: true}
	e.Text = text
	e.ExtendBaseWidget(e)
	e.SetMinRowsVisible(3)

	// What a context menu's Paste or Cut gets past the key handling below
	// is put back.
	e.OnChanged = func(now string) {
		if now != e.text {
			e.SetText(e.text)
		}
	}

	return e
}

// TypedRune implements fyne.Focusable: nothing is typed in.
func (e *readOnlyEntry) TypedRune(rune) {}

// TypedKey implements fyne.Focusable: the keys that move the cursor and
// the selection, and none that edit.
func (e *readOnlyEntry) TypedKey(ev *fyne.KeyEvent) {
	switch ev.Name {
	case fyne.KeyLeft, fyne.KeyRight, fyne.KeyUp, fyne.KeyDown,
		fyne.KeyHome, fyne.KeyEnd, fyne.KeyPageUp, fyne.KeyPageDown:
		e.Entry.TypedKey(ev)
	}
}

// TypedShortcut implements fyne.Shortcutable: copying and selecting all,
// and nothing that changes the text.
func (e *readOnlyEntry) TypedShortcut(s fyne.Shortcut) {
	switch s.(type) {
	case *fyne.ShortcutCopy, *fyne.ShortcutSelectAll:
		e.Entry.TypedShortcut(s)
	}
}
