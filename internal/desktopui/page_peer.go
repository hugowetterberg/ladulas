package desktopui

import (
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// peerPage is one paired machine: who it is and in what state, what "not
// connected" means for a machine this one cannot dial, how sync stands with
// it, and the keys it lends this instance. What the pairing is, what can be
// changed about it and the one way to end it are behind the cog in its
// heading card (decision AF): read once each, and once ever.
//
// The poll never repaints it (desktop.Live); a sheet that changes the
// pairing draws it again (UI.reread). It holds no text field either way.
// Call it on the UI goroutine.
func (u *UI) peerPage(in bridge.InstanceView, fingerprint string) fyne.CanvasObject {
	peer, ok := desktop.FindPeer(in, fingerprint)
	if !ok {
		return page(titleBar("Machine"),
			kit.Section(desktop.NotPairedTitle, desktop.NotPairedNote))
	}

	sections := []fyne.CanvasObject{
		peerCard(peer, u.peerPill(peer), iconButton(kit.IconSettings, func() {
			u.openPairingSheet(peer)
		})),
	}

	if reach, ok := desktop.ReachOf(peer); ok {
		sections = append(sections, reachCard(reach))
	}

	if card := u.syncCard(peer.Fingerprint); card != nil {
		sections = append(sections, card)
	}

	if lent := desktop.LentBy(in, peer); len(lent) > 0 {
		rows := make([]fyne.CanvasObject, 0, len(lent))

		for _, key := range lent {
			rows = append(rows, borrowedRow(key, false))
		}

		sections = append(sections, kit.Section(titled(desktop.LentHeading, len(lent)), "", rows...))
	}

	return page(sections...)
}

// peerCard is the page's heading: the machine's picture, its name at the
// size of a page title with its state after it, which way the pairing runs,
// and the cog in the top right corner.
//
// The picture is as tall as the name and a one-line direction under it, and
// stays that size whatever the direction says, so that it does not change
// size from one machine to the next. It is inset by kit.TextInset on every
// side, which lines it up with the text in the cards below and puts its top
// level with the top of the name.
func peerCard(peer bridge.PeerView, state *kit.Pill, cog fyne.CanvasObject) fyne.CanvasObject {
	name := widget.NewLabelWithStyle(peer.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	name.SizeName = theme.SizeNameHeadingText
	name.Truncation = fyne.TextTruncateEllipsis

	title := kit.NewFitRow(
		kit.FitItem{Obj: name, Main: true},
		kit.FitItem{Obj: container.NewCenter(state), Prio: kit.PrioKeep},
	)

	direction := kit.Muted(peer.Direction)
	direction.Wrapping = fyne.TextWrapWord

	side := title.MinSize().Height + kit.Muted(peer.Direction).MinSize().Height - kit.TextInset()

	face := newAvatar(side)
	face.set(peer.Fingerprint)

	inset := kit.TextInset()

	text := container.NewVBox(layout.NewSpacer(), container.New(kit.HeadBody{}, title, direction), layout.NewSpacer())

	return kit.Card(nil, container.NewBorder(nil, nil,
		kit.Pad(inset, inset, inset, faceGap, face.obj),
		container.NewVBox(cog, layout.NewSpacer()),
		text))
}

// peerPill is a machine's state, said again as the clock moves: "last seen
// 4m ago" is worked out here, from the instant the view carries (decision
// CE). Call it on the UI goroutine, while building a page.
func (u *UI) peerPill(peer bridge.PeerView) *kit.Pill {
	pill := kit.NewPill("")

	u.ticking(func(now time.Time) {
		pill.Set(peer.StateAt(now))
	})

	return pill
}

// faceGap is the room between the picture and the text.
const faceGap = 12

// reachCard says what not being connected means for a machine that dials in.
func reachCard(reach desktop.PeerReach) fyne.CanvasObject {
	icon := kit.NewIconView(kit.IconAlert, theme.ColorNameForeground, 24)
	if reach.Connected {
		icon.Set(kit.IconCheck, theme.ColorNameForeground)
	}

	sub := note(reach.Sub)

	title := kit.Bold(reach.Title)

	return kit.Card(nil, container.NewBorder(nil, nil, besideHeading(icon, title, 24), nil,
		container.New(kit.HeadBody{}, title, sub)))
}

// openPairingSheet is the cog (decision AF): the facts, the name and the key
// access — the two things about a pairing that change without ending it —
// and ending it, asked twice. What the pairing is for is not here and is not
// meant to be (decision AD).
func (u *UI) openPairingSheet(peer bridge.PeerView) {
	held := u.in.Keys

	introduced := desktop.IntroducedHere(u.in, peer)

	u.openSheet(desktop.PairingSheetTitle(peer), func(s *sheet) []fyne.CanvasObject {
		// The machines this one introduced stay paired unless asked
		// otherwise (decision BV): the usual reason to revoke a machine is
		// that it was retired, not that it lied.
		var cascade *kit.Check

		end := u.endPairingPress(s, peer, func() bool {
			return cascade != nil && cascade.Checked
		})
		s.actions(end.said, kit.DangerAction(end.button))

		ending := []fyne.CanvasObject{note(desktop.EndNote)}

		if len(introduced) > 0 {
			names := make([]string, 0, len(introduced))
			for _, other := range introduced {
				names = append(names, other.Name)
			}

			cascade = kit.NewCheck(desktop.CascadeChoice(names), nil)
			ending = append(ending, cascade)
		}

		return []fyne.CanvasObject{
			panel(factGrid(desktop.PeerFacts(peer)), note(desktop.PeerFactsNote)),
			heading(desktop.NameHeading),
			u.renameCard(peer),
			heading(desktop.AccessHeading),
			u.newPeerKeysCard(peer, held).obj,
			heading(desktop.EndHeading),
			panel(ending...),
		}
	})
}

// renameCard changes what this side calls the machine.
func (u *UI) renameCard(peer bridge.PeerView) fyne.CanvasObject {
	current := peer.Name

	name, nameField := textField(desktop.RenameLabel, current, current)
	said := newSaid()

	var rename *kit.Button

	rename = kit.NewButton(desktop.RenameButton, kit.ButtonSecondary, func() {
		wanted, refusal := desktop.RenameCheck(current, name.Text)
		if refusal != "" {
			setSaid(said, refusal)
			u.focus(name)

			return
		}

		rename.Disable()
		setSaid(said, "")

		u.Go(func() {
			now, err := u.host.API().RenamePeer(bridge.RenamePeerBody{
				Peer: peer.Fingerprint, Name: wanted,
			})

			u.do(func() {
				rename.Enable()

				if err != nil {
					setSaid(said, sentence(err.Error()))

					return
				}

				if now.Name != "" {
					wanted = now.Name
				}

				current = wanted
				setSaid(said, desktop.Renamed(wanted))
			})

			if err == nil {
				u.reread()
			}
		})
	})

	return panel(container.NewVBox(note(desktop.RenameNote), nameField, buttons(rename), said))
}

// peerKeysCard is which of this machine's keys the peer may sign with: a
// choice of three, then the ticked list, applied whole (decision T). One
// press, since pressing again with the old boxes undoes it. Use it on the UI
// goroutine.
type peerKeysCard struct {
	obj  *fyne.Container
	form *desktop.PeerKeys

	title  *widget.Label
	choice *widget.Select
	list   *fyne.Container
	ticks  map[string]*kit.Check
	apply  *kit.Button
	said   *widget.Label
}

func (u *UI) newPeerKeysCard(peer bridge.PeerView, held []bridge.KeyView) *peerKeysCard {
	c := peerKeysCard{obj: container.NewVBox()}

	c.draw(u, peer, held)

	return &c
}

// draw lays the card out from what the peer may use now: at first, and
// again from the daemon's answer.
func (c *peerKeysCard) draw(u *UI, peer bridge.PeerView, held []bridge.KeyView) {
	c.form = desktop.NewPeerKeys(peer, held)
	c.title = kit.Bold(desktop.AccessTitle(peer))
	c.said = newSaid()
	c.ticks = map[string]*kit.Check{}

	labels := make([]string, 0, len(desktop.AccessChoices))
	for _, choice := range desktop.AccessChoices {
		labels = append(labels, choice.Label)
	}

	c.list = container.NewVBox()

	for _, tick := range c.form.Ticks {
		fingerprint := tick.Fingerprint

		check := kit.NewCheck(tick.Label, func(on bool) {
			c.form.Tick(fingerprint, on)
		})
		check.SetChecked(tick.Ticked)

		c.ticks[fingerprint] = check
		c.list.Add(kit.InsetLeading(check))
	}

	if len(c.form.Ticks) == 0 {
		c.list.Add(note(desktop.AccessNoKeys))
	}

	c.choice = widget.NewSelect(labels, func(string) {
		c.form.Choose(desktop.AccessChoices[max(c.choice.SelectedIndex(), 0)].Value)
		kit.ShowIf(c.list, c.form.ShowList())
	})

	for i, choice := range desktop.AccessChoices {
		if choice.Value == c.form.Choice {
			c.choice.SetSelectedIndex(i)
		}
	}

	kit.ShowIf(c.list, c.form.ShowList())

	c.apply = kit.NewButton(desktop.AccessApply, kit.ButtonSecondary, func() {
		c.apply.Disable()
		setSaid(c.said, "")

		body := c.form.Body()

		u.Go(func() {
			answered, err := u.host.API().SetPeerKeys(body)

			u.do(func() {
				if err != nil {
					c.apply.Enable()
					setSaid(c.said, sentence(err.Error()))

					return
				}

				c.draw(u, answered, held)
			})

			if err == nil {
				u.reread()
			}
		})
	})

	c.obj.Objects = []fyne.CanvasObject{panel(container.NewVBox(
		c.title,
		note(desktop.AccessNote),
		field(desktop.AccessLabel, c.choice),
		c.list,
		buttons(c.apply),
		c.said,
	))}
	c.obj.Refresh()
}

// endPairingPress forgets the machine, asked twice: it drops the direction,
// the borrowed keys, the promises made under the pairing and the connection
// it is holding, and getting any of it back means pairing again. It is the
// pairing sheet's destructive action, in its footer.
func (u *UI) endPairingPress(s *sheet, peer bridge.PeerView, cascade func() bool) *pressButton {
	var end *pressButton

	end = newPressButton(desktop.EndPairingPress(peer.Name), func() {
		also := cascade()

		u.Go(func() {
			err := u.host.API().RevokePeer(bridge.PeerBody{Peer: peer.Fingerprint, Cascade: also})

			u.do(func() {
				if err != nil {
					end.fail(err)

					return
				}

				s.close()
				u.navigate(desktop.Home)
			})
		})
	})

	return end
}

// besideHeading is an icon of a size on a card's left edge, level with the
// line of the heading beside it rather than centred on the whole card, and
// inset by kit.TextInset to line up with the card's text.
func besideHeading(icon fyne.CanvasObject, heading *widget.Label, size float32) fyne.CanvasObject {
	top := max((heading.MinSize().Height-size)/2, 0)

	return container.NewVBox(kit.Pad(top, 0, kit.TextInset(), 0, icon), layout.NewSpacer())
}

// cornerPill is a card's state in its top right corner, level with the line
// of the card's heading and inset by kit.TextInset to line up with its text.
func cornerPill(pill fyne.CanvasObject, heading *widget.Label) fyne.CanvasObject {
	top := max((heading.MinSize().Height-pill.MinSize().Height)/2, 0)

	return container.NewVBox(kit.Pad(top, 0, 0, kit.TextInset(), pill), layout.NewSpacer())
}
