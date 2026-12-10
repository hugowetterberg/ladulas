package appui

import (
	"context"
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// peersView is Settings' devices: every machine sync knows, by name and
// whether it is online. The machines are Ladulås's paired ones (decision
// BI), so there is nothing to add, accept, forget or grant here — psync's
// pairing screens went with its pairing — and a device's fingerprint,
// addresses and whether it administers this machine are under Advanced.
type peersView struct {
	u    *UI
	obj  fyne.CanvasObject
	list *picker[*localv1.Peer]

	name     *widget.Label
	detail   *widget.Label
	advanced *widget.Label
	manage   *widget.Button
	right    *fyne.Container
	card     *container.Scroll

	snap *snapshot
}

func newPeersView(u *UI) *peersView {
	v := peersView{
		u: u, name: subheading(""), detail: wrapped(""), advanced: wrapped(""), snap: &snapshot{},
	}
	v.advanced.Selectable = true

	v.list = newPicker(func(p *localv1.Peer) string {
		return nameOr(p.GetName(), shortID(p.GetId())) + " — " + v.peerState(p)
	}, (*localv1.Peer).GetId, func(p *localv1.Peer, ok bool) { v.show(p, ok) })

	v.list.List.HideSeparators = true
	v.list.template(func() fyne.CanvasObject {
		name := bold("")
		state := muted("")
		state.SizeName = theme.SizeNameCaptionText

		return pad(4, 4, 4, 8, container.NewBorder(nil, nil,
			newIconView("monitor", theme.ColorNamePlaceHolder, 20), newDotView(),
			container.New(tightVBox{}, name, pad(-10, 0, 0, 0, state))))
	}, func(p *localv1.Peer, o fyne.CanvasObject) {
		row := o.(*fyne.Container).Objects[0].(*fyne.Container)
		text := row.Objects[0].(*fyne.Container)
		dotv := row.Objects[2].(*dotView)

		text.Objects[0].(*widget.Label).SetText(nameOr(p.GetName(), shortID(p.GetId())))
		text.Objects[1].(*fyne.Container).Objects[0].(*widget.Label).SetText(v.peerState(p))

		c := colorIdle

		switch {
		case p.GetState() == localv1.PeerState_PEER_STATE_PENDING, p.GetNeedsUpgrade():
			c = colorWarn
		case v.snap.connected[p.GetId()]:
			c = colorGood
		}

		dotv.set(c, c)
	})

	v.manage = widget.NewButton("Manage…", func() {
		if p, ok := v.list.Selected(); ok {
			u.manage(p.GetId())
		}
	})

	advanced := widget.NewAccordion(widget.NewAccordionItem("Advanced", v.advanced))

	v.right = container.NewVBox(
		v.name,
		v.detail,
		container.NewHBox(secondary(v.manage)),
		advanced,
	)

	pairing := muted("Machines are paired, and given a tier, in Ladulås: Add a machine, in the sidebar.")
	pairing.Wrapping = fyne.TextWrapWord

	left := container.NewBorder(nil, pad(8, 0, 0, 0, pairing), nil, nil, v.list.List)
	hint := muted("Select a device to see how it is doing.")
	hint.Wrapping = fyne.TextWrapWord
	hint.Alignment = fyne.TextAlignCenter
	placeholder := container.NewVBox(spacer(), hint, spacer())
	v.card = container.NewVScroll(framed(pad(8, 8, 12, 12, v.right)))
	detail := container.NewStack(placeholder, v.card)

	v.obj = container.New(&leftColumn{width: 320, gap: 28}, left, detail)
	v.show(nil, false)

	return &v
}

func (v *peersView) content() fyne.CanvasObject {
	return v.obj
}

func (v *peersView) load(_ context.Context, _ *app.Session, snap *snapshot) (func(), error) {
	return func() {
		v.snap = snap

		v.list.set(snap.peers)

		p, ok := v.list.Selected()
		v.show(p, ok)
	}, nil
}

// peerState is a peer's state in a few words.
func (v *peersView) peerState(p *localv1.Peer) string {
	switch p.GetState() {
	case localv1.PeerState_PEER_STATE_PENDING:
		return "waiting for approval here"
	case localv1.PeerState_PEER_STATE_REQUESTED:
		return "not answering sync"
	case localv1.PeerState_PEER_STATE_PAIRED:
		if p.GetNeedsUpgrade() {
			return "needs an upgrade"
		}

		return onlineState(v.snap, p)
	case localv1.PeerState_PEER_STATE_UNSPECIFIED:
	}

	return "unknown"
}

func (v *peersView) show(p *localv1.Peer, ok bool) {
	remote := v.u.Target().Remote()

	if !ok {
		v.card.Hide()

		return
	}

	v.card.Show()
	v.name.SetText(nameOr(p.GetName(), "unnamed"))

	text := strings.ToUpper(v.peerState(p)[:1]) + v.peerState(p)[1:] + "."

	switch p.GetState() {
	case localv1.PeerState_PEER_STATE_PAIRED:
		if p.GetAdmin() {
			text += " Its tier lets it administer this machine."
		}
	case localv1.PeerState_PEER_STATE_REQUESTED:
		text += " A paired phone is listed here and does not sync yet."
	case localv1.PeerState_PEER_STATE_PENDING, localv1.PeerState_PEER_STATE_UNSPECIFIED:
	}

	if p.GetNeedsUpgrade() {
		text += fmt.Sprintf(" It speaks protocol %d–%d, which this machine does not.",
			p.GetProtocolMin(), p.GetProtocolMax())
	}

	if p.GetLastError() != "" {
		text += "\nLast error: " + p.GetLastError()
	}

	v.detail.SetText(text)

	addrs := strings.Join(p.GetAddresses(), ", ")
	if addrs == "" {
		addrs = "none known"
	}

	admin := "no"
	if p.GetAdmin() {
		admin = "yes"
	}

	v.advanced.SetText(fmt.Sprintf("Fingerprint: %s\nAddresses: %s\nLast seen: %s\nMay administer this machine: %s",
		p.GetId(), addrs, when(p.GetLastSeen().AsTime()), admin))

	paired := p.GetState() == localv1.PeerState_PEER_STATE_PAIRED

	showIf(v.manage, paired && !remote)
	enable(v.manage, paired && !remote)

	v.manage.SetText("Manage " + nameOr(p.GetName(), "it") + "…")
}

func showIf(o fyne.CanvasObject, on bool) {
	if on {
		o.Show()
	} else {
		o.Hide()
	}
}

func nameOr(name, fallback string) string {
	if name == "" {
		return fallback
	}

	return name
}

func enable(b *widget.Button, on bool) {
	if on {
		b.Enable()
	} else {
		b.Disable()
	}
}
