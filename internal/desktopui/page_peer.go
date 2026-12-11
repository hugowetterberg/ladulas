package desktopui

import (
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
		peerCard(peer, iconButton(kit.IconSettings, func() {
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

// peerCard is the page's heading: the machine's picture, as tall as the
// card, its name at the size of a page title with its state after it, which
// way the pairing runs, and the cog in the top right corner.
func peerCard(peer bridge.PeerView, cog fyne.CanvasObject) fyne.CanvasObject {
	face := newFillAvatar()
	face.set(peer.Fingerprint)

	name := widget.NewLabelWithStyle(peer.Name, fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	name.SizeName = theme.SizeNameHeadingText
	name.Truncation = fyne.TextTruncateEllipsis

	title := kit.NewFitRow(
		kit.FitItem{Obj: name, Main: true},
		kit.FitItem{Obj: container.NewCenter(kit.NewPill(peer.State)), Prio: kit.PrioKeep},
	)

	direction := kit.Muted(peer.Direction)
	direction.Wrapping = fyne.TextWrapWord

	text := container.New(kit.HeadBody{}, title, direction)

	return kit.Card(nil, container.NewBorder(nil, nil, nil,
		container.NewVBox(cog, layout.NewSpacer()),
		kit.Pad(0, 0, kit.TextInset(), 0, container.New(&besideFace{face: face}, face.obj, text))))
}

// besideFace lays a picture out as a square as tall as the text beside it,
// and the text in what is left of the width.
type besideFace struct {
	face *avatar
}

// faceGap is the room between the picture and the text.
const faceGap = 12

func (b *besideFace) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	side := size.Height

	objs[0].Move(fyne.NewPos(0, 0))
	objs[0].Resize(fyne.NewSize(side, side))
	b.face.round(side)

	objs[1].Move(fyne.NewPos(side+faceGap, 0))
	objs[1].Resize(fyne.NewSize(max(size.Width-side-faceGap, 0), size.Height))
}

func (b *besideFace) MinSize(objs []fyne.CanvasObject) fyne.Size {
	text := objs[1].MinSize()

	return fyne.NewSize(text.Height+faceGap+text.Width, text.Height)
}

// reachCard says what not being connected means for a machine that dials in.
func reachCard(reach desktop.PeerReach) fyne.CanvasObject {
	icon := kit.NewIconView(kit.IconAlert, theme.ColorNameForeground, 24)
	if reach.Connected {
		icon.Set(kit.IconCheck, theme.ColorNameForeground)
	}

	sub := note(reach.Sub)

	return kit.Card(nil, container.NewBorder(nil, nil, kit.Pad(0, 0, kit.TextInset(), 0, icon), nil,
		container.New(kit.HeadBody{}, kit.Bold(reach.Title), sub)))
}

// openPairingSheet is the cog (decision AF): the facts, the name and the key
// access — the two things about a pairing that change without ending it —
// and ending it, asked twice. What the pairing is for is not here and is not
// meant to be (decision AD).
func (u *UI) openPairingSheet(peer bridge.PeerView) {
	held := u.snap.Instance.Keys

	u.openSheet(desktop.PairingSheetTitle(peer), func(s *sheet) []fyne.CanvasObject {
		return []fyne.CanvasObject{
			panel(factGrid(desktop.PeerFacts(peer)), note(desktop.PeerFactsNote)),
			heading(desktop.NameHeading),
			u.renameCard(peer),
			heading(desktop.AccessHeading),
			u.newPeerKeysCard(peer, held).obj,
			heading(desktop.EndHeading),
			u.endPairingCard(s, peer),
		}
	})
}

// renameCard changes what this side calls the machine.
func (u *UI) renameCard(peer bridge.PeerView) fyne.CanvasObject {
	current := peer.Name

	name, nameField := textField(desktop.RenameLabel, current, current)
	said := newSaid()

	var rename *widget.Button

	rename = widget.NewButton(desktop.RenameButton, func() {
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
	ticks  map[string]*widget.Check
	apply  *widget.Button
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
	c.ticks = map[string]*widget.Check{}

	labels := make([]string, 0, len(desktop.AccessChoices))
	for _, choice := range desktop.AccessChoices {
		labels = append(labels, choice.Label)
	}

	c.list = container.NewVBox()

	for _, tick := range c.form.Ticks {
		fingerprint := tick.Fingerprint

		check := widget.NewCheck(tick.Label, func(on bool) {
			c.form.Tick(fingerprint, on)
		})
		check.SetChecked(tick.Ticked)

		c.ticks[fingerprint] = check
		c.list.Add(check)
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

	c.apply = widget.NewButton(desktop.AccessApply, func() {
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

// endPairingCard forgets the machine, asked twice: it drops the direction,
// the borrowed keys, the promises made under the pairing and the connection
// it is holding, and getting any of it back means pairing again.
func (u *UI) endPairingCard(s *sheet, peer bridge.PeerView) fyne.CanvasObject {
	var end *pressButton

	end = newPressButton(desktop.EndPairingPress(peer.Name), func() {
		u.Go(func() {
			err := u.host.API().RevokePeer(bridge.PeerBody{Peer: peer.Fingerprint})

			u.do(func() {
				if err != nil {
					end.fail(err)

					return
				}

				s.close()
				u.navigate(desktop.Home)
			})

			u.pollNow()
		})
	})

	return panel(container.NewVBox(note(desktop.EndNote), buttons(end.button), end.said))
}
