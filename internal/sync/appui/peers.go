package appui

import (
	"context"
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// peersView is Settings' devices: every peer by name and whether it is
// online, pairing requests first. A device's details show what it needs
// done; its fingerprint, addresses and admin access are under Advanced.
type peersView struct {
	u    *UI
	obj  fyne.CanvasObject
	list *picker[*localv1.Peer]

	name       *widget.Label
	detail     *widget.Label
	advanced   *widget.Label
	grantAdmin *widget.Check
	accept     *widget.Button
	manage     *widget.Button
	forget     *widget.Button
	grant      *widget.Button
	revoke     *widget.Button
	right      *fyne.Container
	card       *container.Scroll

	addresses   *widget.Entry
	probeResult *widget.Label
	approve     *widget.Button
	probed      *localv1.ProbePeerResponse
	probedAddrs []string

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

	v.grantAdmin = widget.NewCheck("Also let it administer this machine", nil)

	v.accept = highButton("Accept…", func() {
		p, ok := v.list.Selected()
		if !ok {
			return
		}

		grant := v.grantAdmin.Checked

		u.act(func(ctx context.Context, s *app.Session) error {
			_, err := s.AcceptPeer(ctx, p, grant, u.Confirm)

			return err //nolint:wrapcheck // described by app.Describe
		})
	})

	v.manage = widget.NewButton("Manage…", func() {
		if p, ok := v.list.Selected(); ok {
			u.manage(p.GetId())
		}
	})

	v.forget = widget.NewButton("Forget", func() {
		p, ok := v.list.Selected()
		if !ok {
			return
		}

		u.act(func(ctx context.Context, s *app.Session) error { return s.ForgetPeer(ctx, p.GetId()) })
	})
	v.forget.Importance = widget.DangerImportance

	v.grant = widget.NewButton("Grant admin…", func() {
		p, ok := v.list.Selected()
		if !ok {
			return
		}

		u.act(func(ctx context.Context, s *app.Session) error { return s.GrantAdmin(ctx, p, u.Confirm) })
	})

	v.revoke = widget.NewButton("Revoke admin", func() {
		p, ok := v.list.Selected()
		if !ok {
			return
		}

		u.act(func(ctx context.Context, s *app.Session) error { return s.RevokeAdmin(ctx, p.GetId()) })
	})

	v.addresses = widget.NewEntry()
	v.addresses.SetPlaceHolder("192.168.1.20:8486 host.tailnet.ts.net:8486")

	v.probeResult = wrapped("")
	v.probeResult.Selectable = true

	find := widget.NewButton("Find", func() {
		addrs := strings.Fields(v.addresses.Text)
		if len(addrs) == 0 {
			return
		}

		u.Go(func() { v.probe(addrs) })
	})

	v.approve = highButton("Approve…", func() {
		probed, addrs := v.probed, v.probedAddrs
		if probed == nil {
			return
		}

		grant := v.grantAdmin.Checked

		u.act(func(ctx context.Context, s *app.Session) error {
			_, err := s.AddPeer(ctx, addrs, probed.GetId(), grant, u.Confirm)
			if err == nil {
				v.u.do(v.clearProbe)
			}

			return err //nolint:wrapcheck // described by app.Describe
		})
	})

	v.clearProbe()

	addForm := container.NewVBox(
		muted("Give its addresses, separated by spaces. Its fingerprint is shown before it is pinned."),
		container.NewBorder(nil, nil, nil, find, v.addresses),
		v.probeResult,
		container.NewHBox(v.approve),
	)

	add := u.iconButton("plus", "Add device", func() {
		d := dialog.NewCustom("Add a device", "Close", addForm, u.Window)
		d.Resize(fyne.NewSize(560, 320))
		d.Show()
	})

	advanced := widget.NewAccordion(widget.NewAccordionItem("Advanced",
		container.NewVBox(v.advanced, container.NewHBox(v.grant, v.revoke))))

	v.right = container.NewVBox(
		v.name,
		v.detail,
		v.grantAdmin,
		container.NewHBox(v.accept, secondary(v.manage)),
		advanced,
		divider(),
		container.NewHBox(secondary(v.forget)),
	)

	left := container.NewBorder(nil, pad(8, 0, 0, 0, container.NewHBox(secondary(add))), nil, nil, v.list.List)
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

func (v *peersView) load(_ context.Context, s *app.Session, snap *snapshot) (func(), error) {
	remote := s.Target().Remote()

	return func() {
		v.snap = snap

		// Admin is granted only on the machine itself.
		if remote {
			v.grantAdmin.SetChecked(false)
			v.grantAdmin.Disable()
		} else {
			v.grantAdmin.Enable()
		}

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
		return "waiting for approval there"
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
	case localv1.PeerState_PEER_STATE_PENDING:
		text += " Accept it once its fingerprint, under Advanced, matches psync peer list on that machine."
	case localv1.PeerState_PEER_STATE_PAIRED:
		if p.GetAdmin() {
			text += " It may administer this machine."
		}
	case localv1.PeerState_PEER_STATE_REQUESTED, localv1.PeerState_PEER_STATE_UNSPECIFIED:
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

	pending := p.GetState() == localv1.PeerState_PEER_STATE_PENDING
	paired := p.GetState() == localv1.PeerState_PEER_STATE_PAIRED

	showIf(v.accept, pending)
	showIf(v.grantAdmin, pending)
	showIf(v.manage, paired && !remote)

	enable(v.accept, pending)
	enable(v.manage, paired && !remote)
	enable(v.forget, true)
	enable(v.grant, !remote && !p.GetAdmin() && paired)
	enable(v.revoke, !remote && p.GetAdmin())

	v.manage.SetText("Manage " + nameOr(p.GetName(), "it") + "…")
}

func showIf(o fyne.CanvasObject, on bool) {
	if on {
		o.Show()
	} else {
		o.Hide()
	}
}

func (v *peersView) probe(addrs []string) {
	ctx, cancel := context.WithTimeout(v.u.ctx, callTimeout)
	defer cancel()

	res, err := v.u.session().ProbePeer(ctx, addrs)

	v.u.do(func() {
		if err != nil {
			v.clearProbe()
			v.probeResult.SetText(app.Describe(err))

			return
		}

		v.probed, v.probedAddrs = res, addrs
		v.probeResult.SetText(fmt.Sprintf("Found at %s, with the fingerprint\n%s\n"+
			"Compare it with psync peer list on that machine before approving.",
			res.GetAddress(), res.GetId()))
		v.approve.Enable()
	})
}

func (v *peersView) clearProbe() {
	v.probed, v.probedAddrs = nil, nil
	v.probeResult.SetText("")
	v.approve.Disable()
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
