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
// and what has been promised. It is read-only but for Revoke and the rows
// that open a waiting request: calling off a pairing and extending a grant
// are phase 7's. The poll redraws it, so it holds no text field (decision AF).
// Call it on the UI goroutine.
func (u *UI) homePage(in bridge.InstanceView) fyne.CanvasObject {
	sections := []fyne.CanvasObject{kit.Heading("Home")}

	sections = append(sections, u.waitingSection(in.Pending))

	if len(in.Pairings) > 0 {
		sections = append(sections, pairingsSection(in.Pairings))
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

// pairingsSection lists the pairings this side has answered and the other
// side has not, which have no card and never will: without a row here
// there would be no way to see one (§7). Calling one off is phase 7's.
func pairingsSection(pairings []bridge.PairingSummaryView) fyne.CanvasObject {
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

		rows = append(rows, container.New(kit.TightVBox{},
			kit.Row([]fyne.CanvasObject{kit.Bold(name), kit.Muted(state)}),
			fingerprint))
	}

	return kit.Section(titled("Pairings under way", len(pairings)), "", rows...)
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

	rows = append(rows, kit.Hyperlink("Add a machine", func() {
		u.navigate(desktop.Route{Name: desktop.RoutePair})
	}))

	note := ""
	if len(peers) == 0 && !pairing {
		note = "No machines yet. A paired machine can approve for this one, " +
			"or ask it to approve."
	}

	return kit.Section(titled("Paired instances", len(peers)), note, rows...)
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
		right = append(right, u.revokeButton(grant))
	}

	row := kit.Row([]fyne.CanvasObject{kit.Bold(grant.Description), kit.Muted(expires)}, right...)

	if !grant.RevokePending {
		return row
	}

	holder := grant.Delegate
	if holder == "" {
		holder = "The machine holding it"
	}

	return container.New(kit.TightVBox{}, row, kit.Wrapped(holder+
		" has not been reached, so it is still signing. It stops the moment "+
		"this instance gets through."))
}

// revokeButton takes a grant back, after asking: a promise ended is one
// somebody has to make again.
func (u *UI) revokeButton(grant bridge.GrantSummaryView) *widget.Button {
	id := grant.ID

	b := widget.NewButton("Revoke", func() {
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
	b.Importance = widget.DangerImportance

	return b
}

// delegationsSection lists the promises made to this instance. Revoking one
// is the approver's, so there is no button.
func delegationsSection(items []bridge.DelegationSummaryView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(items))

	for _, item := range items {
		rows = append(rows, kit.Row([]fyne.CanvasObject{
			kit.Bold(item.Description),
			kit.Muted(item.Expires + " · from " + item.Approver),
		}))
	}

	return kit.Section(titled("Given to this instance", len(items)), "", rows...)
}

// titled is a section's title with its count.
func titled(title string, n int) string {
	return title + " · " + strconv.Itoa(n)
}

// page lays sections out as a scrolling page with the window's margins.
func page(sections ...fyne.CanvasObject) fyne.CanvasObject {
	return container.NewVScroll(kit.Pad(16, 24, kit.PageMargin, kit.PageMargin,
		container.NewVBox(sections...)))
}
