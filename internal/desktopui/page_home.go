package desktopui

import (
	"fmt"
	"strconv"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// homePage is what is waiting, what is under way, who this is paired with,
// and what has been promised. The poll redraws it, so it holds no text field
// (decision AF): extending a grant is a sheet, and the rest of what it does
// is buttons. Call it on the UI goroutine.
func (u *UI) homePage(in bridge.InstanceView) fyne.CanvasObject {
	sections := []fyne.CanvasObject{kit.Heading("Home")}

	sections = append(sections, u.waitingSection(in.Pending))

	// A key a paired machine has handed this one is waiting for somebody
	// here too, and it is the half of a handover this end alone can finish
	// (decision S). It is not in the section above because that one is
	// approval requests, each with a card and a popup of its own.
	if len(in.Offers) > 0 {
		sections = append(sections, u.offersSection(desktop.HomeOffersHeading, "", in.Offers))
	}

	if len(in.Pairings) > 0 {
		sections = append(sections, u.pairingsSection(in.Pairings))
	}

	sections = append(sections,
		u.peersSection(in.Peers, len(in.Pairings) > 0),
		u.grantsSection(in.Grants))

	// The promises somebody else made about this instance, which it keeps
	// for itself (decision P). Only drawn when there are some: an empty
	// list on a machine that never asked for one is a heading about a
	// mechanism rather than about this instance.
	if len(in.Delegations) > 0 {
		sections = append(sections, delegationsSection(in.Delegations))
	}

	return page(sections...)
}

// waitingSection lists the requests waiting for an answer. A row opens the
// request's page, the popup's card answered in the pane — which is where a
// popup closed by accident, or never seen, is answered from (decision AA).
func (u *UI) waitingSection(pending []bridge.PendingView) fyne.CanvasObject {
	if len(pending) == 0 {
		return kit.Section("Waiting for you", "Nothing is waiting. A signature "+
			"or a pairing that needs an answer is listed here until it is answered.")
	}

	rows := make([]fyne.CanvasObject, 0, len(pending))

	for _, item := range pending {
		route := desktop.Route{Name: desktop.RouteRequest, ID: item.ID}

		title := kit.NewTapLabel(item.Title, fyne.TextStyle{Bold: true}, func() {
			u.navigate(route)
		})

		left := []fyne.CanvasObject{title}
		if item.Subject != "" {
			left = append(left, kit.Muted(item.Subject))
		}

		rows = append(rows, kit.Row(left, kit.Muted(item.Since)))
	}

	return kit.Section(titled("Waiting for you", len(pending)), "", rows...)
}

// pairingsSection lists the pairings under way, the ones this side has
// answered and the other side has not among them, which have no card and
// never will: without a row here there would be no way to see one, let alone
// call it off (§7).
func (u *UI) pairingsSection(pairings []bridge.PairingSummaryView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(pairings))

	for _, item := range pairings {
		name := item.Name
		if name == "" {
			name = "A machine"
		}

		state := item.State
		if item.Direction != "" {
			state += " — " + item.Direction
		}

		fingerprint := kit.Mono(item.Fingerprint)
		fingerprint.Importance = widget.LowImportance

		var right []fyne.CanvasObject

		if id := desktop.PairingRequestID(item); id != "" {
			route := desktop.Route{Name: desktop.RouteRequest, ID: id}

			right = append(right, rowButton(desktop.Answer, kit.ButtonSecondary, func() {
				u.navigate(route)
			}))
		}

		right = append(right, u.callOffButton(item.Session))

		rows = append(rows, container.New(kit.TightVBox{},
			kit.Row([]fyne.CanvasObject{kit.Bold(name), kit.Muted(state)}, right...),
			fingerprint))
	}

	return kit.Section(titled("Pairings under way", len(pairings)), "", rows...)
}

// callOffButton withdraws a pairing under way. One press, as in the viewer:
// nothing has been written down on either side yet, and the other machine
// can be asked again.
func (u *UI) callOffButton(session string) *kit.Button {
	var b *kit.Button

	b = rowButton(desktop.CallOff, kit.ButtonDanger, func() {
		b.Disable()

		u.Go(func() {
			err := u.host.API().Withdraw(session)
			if err != nil {
				u.do(b.Enable)
				u.toast(sentence(err.Error()))
			}

			u.pollNow()
		})
	})

	return b
}

// peersSection lists the paired machines, each opening its page, and the way
// to add one.
func (u *UI) peersSection(peers []bridge.PeerView, pairing bool) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(peers)+1)

	for _, peer := range peers {
		route := desktop.Route{Name: desktop.RoutePeer, ID: peer.Fingerprint}

		name := kit.NewTapLabel(peer.Name, fyne.TextStyle{Bold: true}, func() {
			u.navigate(route)
		})

		summary := peer.Summary
		if summary == "" {
			summary = peer.Direction
		}

		rows = append(rows, kit.Row(
			[]fyne.CanvasObject{name, kit.Muted(summary)},
			kit.NewPill(peer.State)))
	}

	actions := []fyne.CanvasObject{rowAddButton("Add a machine", func() {
		u.navigate(desktop.Route{Name: desktop.RoutePair})
	})}

	// Introducing them to each other needs two of them (decision BV).
	if len(peers) >= 2 {
		actions = append(actions, u.meshButton())
	}

	rows = append(rows, buttons(actions...))

	note := ""
	if len(peers) == 0 && !pairing {
		note = "No machines yet. A paired machine can approve for this one, " +
			"or ask it to approve."
	}

	return kit.Section(titled("Paired instances", len(peers)), note, rows...)
}

// meshButton introduces the paired machines to each other (decision BV), and
// says in a toast what it did.
func (u *UI) meshButton() *kit.Button {
	var b *kit.Button

	b = kit.NewButton(desktop.MeshButton, kit.ButtonPlain, func() {
		b.Disable()

		u.Go(func() {
			pairs, err := u.host.API().Mesh()

			u.do(func() {
				b.Enable()

				switch {
				case err != nil:
					u.toast(sentence(err.Error()))
				default:
					u.toast(desktop.MeshDone(len(pairs)))
				}
			})
		})
	})

	return b
}

// grantsSection lists the live grants, with Revoke on each that is not
// already on its way out.
func (u *UI) grantsSection(grants []bridge.GrantSummaryView) fyne.CanvasObject {
	if len(grants) == 0 {
		return kit.Section("Live grants", "No live grants. Approving "+
			"something “for a while” makes one, and it is listed here until "+
			"it runs out.")
	}

	rows := make([]fyne.CanvasObject, 0, len(grants))

	for _, grant := range grants {
		rows = append(rows, u.grantRow(grant))
	}

	return kit.Section(titled("Live grants", len(grants)), "", rows...)
}

func (u *UI) grantRow(grant bridge.GrantSummaryView) fyne.CanvasObject {
	expires := grant.Expires
	if grant.Delegated {
		delegate := grant.Delegate
		if delegate == "" {
			delegate = "a paired machine"
		}

		expires += " · on " + delegate
	}

	var right []fyne.CanvasObject

	if grant.UseCount > 0 {
		right = append(right, kit.NewPill(strconv.Itoa(grant.UseCount)))
	}

	// A grant revoked here and not yet delivered is still being kept on
	// the machine holding it: the row says so rather than offering to do
	// again what has been done.
	if grant.RevokePending {
		right = append(right, kit.NewPill("pending revoke"))
	} else {
		right = append(right, rowButton(desktop.ExtendButton, kit.ButtonSecondary, func() {
			u.openExtendSheet(grant)
		}), u.revokeButton(grant))
	}

	parts := []fyne.CanvasObject{
		kit.Row([]fyne.CanvasObject{kit.Bold(grant.Description), kit.Muted(expires)}, right...),
	}

	if grant.RevokePending {
		holder := grant.Delegate
		if holder == "" {
			holder = "The machine holding it"
		}

		parts = append(parts, kit.Wrapped(holder+
			" has not been reached, so it is still signing. It stops the moment "+
			"this instance gets through."))
	}

	covered := desktop.CoveredOf(grant)

	switch {
	case covered.Title != "":
		parts = append(parts, newFold(covered.Title, nil, func() fyne.CanvasObject {
			lines := make([]fyne.CanvasObject, 0, len(covered.Lines)+1)

			for _, line := range covered.Lines {
				lines = append(lines, kit.Muted(line))
			}

			if covered.Note != "" {
				lines = append(lines, note(covered.Note))
			}

			return container.New(kit.TightVBox{}, lines...)
		}).obj)
	case covered.Note != "":
		parts = append(parts, note(covered.Note))
	}

	if len(parts) == 1 {
		return parts[0]
	}

	return container.New(kit.TightVBox{}, parts...)
}

// openExtendSheet puts more time on a promise, counted from now (decision
// V). A delegated promise has to reach its holder for the new time to count,
// and one that could not be delivered did not happen: the error is said and
// the sheet stays open on it, since closing would say the extension took.
func (u *UI) openExtendSheet(grant bridge.GrantSummaryView) {
	clock := desktop.NewExtendClock(u.snap.Instance.Settings)

	u.openSheet(desktop.ExtendTitle, func(s *sheet) []fyne.CanvasObject {
		said := newSaid()

		var picker *clockPicker

		picker = newClockPicker(desktop.ExtendClockLabel, clock, func() {
			picker.busy(true)
			setSaid(said, "")

			body := bridge.ExtendGrantBody{Seconds: clock.Seconds()}

			u.Go(func() {
				err := u.host.API().ExtendGrant(grant.ID, body)

				u.do(func() {
					if err != nil {
						picker.busy(false)
						setSaid(said, sentence(err.Error()))

						return
					}

					s.close()
				})

				u.pollNow()
			})
		})

		parts := []fyne.CanvasObject{note(desktop.ExtendNote(grant)), picker.obj}

		if delegated := desktop.ExtendDelegatedNote(grant); delegated != "" {
			parts = append(parts, note(delegated))
		}

		s.actions(said, kit.PrimaryAction(picker.confirm, ""))

		return parts
	})
}

// revokeButton takes a grant back, after asking: a promise ended is one
// somebody has to make again.
func (u *UI) revokeButton(grant bridge.GrantSummaryView) *kit.Button {
	id := grant.ID

	b := rowButton("Revoke", kit.ButtonDanger, func() {
		u.Confirm("Revoke this grant?", grant.Description+"\n\nWhat it covers "+
			"asks again from the next request on.", "Revoke", func() {
			u.act("Revoked.", func() error {
				if err := u.host.API().RevokeGrant(id); err != nil {
					return fmt.Errorf("revoke the grant: %w", err)
				}

				return nil
			})
		})
	})

	return b
}

// delegationsSection lists the promises made to this instance. Revoking one
// is the approver's, so there is no button.
func delegationsSection(items []bridge.DelegationSummaryView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(items))

	for _, item := range items {
		var right []fyne.CanvasObject
		if item.UseCount > 0 {
			right = append(right, kit.NewPill(strconv.Itoa(item.UseCount)))
		}

		row := kit.Row([]fyne.CanvasObject{
			kit.Bold(item.Description),
			kit.Muted(item.Expires + " · from " + item.Approver),
		}, right...)

		// A machine that has been out of touch owes an account rather than
		// having done anything wrong, and the row says which it is.
		if unreported := desktop.Unreported(item); unreported != "" {
			row = container.New(kit.TightVBox{}, row, note(unreported))
		}

		rows = append(rows, row)
	}

	return kit.Section(titled("Given to this instance", len(items)), "", rows...)
}

// titled is a section's title with its count.
func titled(title string, n int) string {
	return title + " · " + strconv.Itoa(n)
}

// page lays sections out as a scrolling page with the window's margins.
func page(sections ...fyne.CanvasObject) fyne.CanvasObject {
	return kit.PageScroll(container.NewVBox(sections...))
}
