package desktopui

import (
	"fmt"
	"strconv"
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

// homePage is a dashboard (decision CC): what is waiting, when anything is;
// the machines as faces; the live grants as cards with the time they have
// left; the latest decisions as they happen; and sync's time to reconcile.
// The poll builds it again when what it draws changes, so it holds no text
// field (decision AF): extending a grant is a sheet, and the rest of what it
// does is buttons. The clocks, the feed and the sync badge move in between,
// in u.home. Call it on the UI goroutine.
func (u *UI) homePage(in bridge.InstanceView) fyne.CanvasObject {
	if u.home != nil {
		u.home.stop()
	}

	h := newHomeView(u)
	h.setPeople(in)
	u.home = h

	title := kit.Heading("Home")

	var badge fyne.CanvasObject

	if u.syncSocket != "" {
		h.sync = newSyncBadge(func() {
			u.navigate(desktop.Route{Name: desktop.RouteSync})
		})
		badge = h.sync.obj
	}

	sections := []fyne.CanvasObject{container.NewBorder(nil, nil, nil, badge, title)}

	// Only while something waits: an empty "Waiting for you" was a heading
	// about a mechanism on every Home, above everything that was actually
	// going on.
	if len(in.Pending) > 0 {
		sections = append(sections, h.waitingSection(in.Pending))
	}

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

	sections = append(sections, h.machinesSection(in.Peers, len(in.Pairings) > 0))

	h.feed = container.NewStack()
	h.setRecent(in.Recent)

	activity := container.New(kit.TightVBox{},
		baselined([]fyne.CanvasObject{kit.Subheading(desktop.HomeActivityHeading)},
			kit.Hyperlink(desktop.HomeAllActivity, func() {
				u.navigate(desktop.Route{Name: desktop.RouteActivity})
			})),
		h.feed)

	// Hairlines between machines, grants and the feed: three things going
	// on, each its own, rather than one column of headings.
	sections = append(sections, kit.Rule(), kit.NewRuledAside(u.relayout, homeAsideGap,
		kit.NewPreferred(homeGrantsWidth, h.grantsSection(in.Grants, in.EndedGrants)),
		kit.NewPreferred(homeFeedWidth, activity)))

	// The promises somebody else made about this instance, which it keeps
	// for itself (decision P). Only drawn when there are some: an empty
	// list on a machine that never asked for one is a heading about a
	// mechanism rather than about this instance.
	if len(in.Delegations) > 0 {
		sections = append(sections, delegationsSection(in.Delegations))
	}

	h.obj = page(sections...)
	h.start()

	return h.obj
}

// The sizes Home draws faces and columns at.
const (
	// tileFace is a machine tile's face, and tileSize the tile.
	tileFace float32 = 64
	// cardFace is a grant card's face, waitFace a waiting request's, and
	// feedFace a feed row's.
	cardFace float32 = 36
	waitFace float32 = 40
	feedFace float32 = 26
	// faceRound is a face's corner radius as a share of its size: the
	// rounded square the phones draw faces in.
	faceRound = 0.25
	// homeFeedWidth is the activity feed's column, beside the grants, and
	// homeAsideGap the gap between them that their hairline runs down.
	homeFeedWidth float32 = 340
	homeAsideGap  float32 = 40
	// homeGrantsWidth is the narrowest the grants column is drawn beside
	// the feed: two cards a row with room for their words. Narrower, the
	// feed goes under it.
	homeGrantsWidth float32 = 380
	// homeTuck draws a line up under the one above it, into the padding
	// the two labels leave between them.
	homeTuck = 10
)

var tileSize = fyne.NewSize(120, 132)

// A grant card's spacing, as in the design: its text cardInset in from its
// edge, cardRhythm between its parts, and grantGap between two cards.
const (
	cardInset  float32 = 14
	cardRhythm float32 = 10
	grantGap   float32 = 14
)

// baselined lays a heading out with what goes beside it — a count, a link,
// a button — sitting on the heading's baseline rather than on its top: the
// heading's text is bigger, so lining the boxes' tops up left the smaller
// words floating above its line. Labels keep the same padding under their
// text, so lining up the bottoms lines up the baselines.
func baselined(left []fyne.CanvasObject, right fyne.CanvasObject) fyne.CanvasObject {
	row := make([]fyne.CanvasObject, 0, len(left))

	for _, o := range left {
		row = append(row, container.NewVBox(layout.NewSpacer(), o))
	}

	if right == nil {
		return container.NewHBox(row...)
	}

	return container.NewBorder(nil, nil, container.NewHBox(row...),
		container.NewVBox(layout.NewSpacer(), right))
}

// waitingSection lists the requests waiting for an answer, each with the
// face of the machine that asked. Answer opens the request's page, the
// popup's card answered in the pane — which is where a popup closed by
// accident, or never seen, is answered from (decision AA).
func (h *homeView) waitingSection(pending []bridge.PendingView) fyne.CanvasObject {
	rows := make([]fyne.CanvasObject, 0, len(pending)+1)

	head := container.NewHBox(kit.Subheading(desktop.HomeWaitingHeading), container.NewCenter(kit.NewPill(strconv.Itoa(len(pending)))))
	rows = append(rows, head)

	for _, item := range pending {
		route := desktop.Route{Name: desktop.RouteRequest, ID: item.ID}

		face := newShapedAvatar(waitFace, waitFace*faceRound)
		face.set(item.RequesterFingerprint)

		title := kit.Bold(item.Title)
		title.Truncation = fyne.TextTruncateEllipsis

		text := []fyne.CanvasObject{title}

		if item.Subject != "" {
			subject := kit.Muted(item.Subject)
			subject.Truncation = fyne.TextTruncateEllipsis
			text = append(text, kit.Pad(-homeTuck, 0, 0, 0, subject))
		}

		since := kit.Muted("")
		since.SizeName = theme.SizeNameCaptionText

		if at, err := time.Parse(time.RFC3339, item.Since); err == nil {
			h.ages = append(h.ages, &ageLabel{label: since, at: at})
		}

		answer := rowButton(desktop.Answer, kit.ButtonPrimary, func() {
			h.u.navigate(route)
		})

		right := container.NewHBox(container.NewCenter(since), container.NewCenter(answer))

		rows = append(rows, container.NewBorder(nil, nil, kit.Pad(0, 0, 0, 4, face.obj), right,
			container.NewVBox(layout.NewSpacer(), container.New(kit.TightVBox{}, text...), layout.NewSpacer())))
	}

	body := kit.Pad(10, 12, 14, 14, container.NewVBox(rows...))

	return container.NewStack(kit.NewSurface(kit.ColorNameTint, kit.ColorNameBorder, 12), body)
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

// machinesSection draws the paired machines as faces, each opening its
// page, with the way to add one as the last tile and the way to introduce
// them to each other in the heading.
func (h *homeView) machinesSection(peers []bridge.PeerView, pairing bool) fyne.CanvasObject {
	u := h.u

	tiles := make([]fyne.CanvasObject, 0, len(peers)+1)
	reached := 0

	for _, peer := range peers {
		if kit.ToneOf(peer.State) == kit.ToneGood {
			reached++
		}

		tiles = append(tiles, u.machineTile(peer))
	}

	tiles = append(tiles, u.addMachineTile())

	head := []fyne.CanvasObject{kit.Subheading(desktop.HomeMachinesHeading)}

	if len(peers) > 0 {
		head = append(head, kit.Muted(desktop.HomeMachinesCount(len(peers), reached)))
	}

	var right fyne.CanvasObject

	// Introducing them to each other needs two of them (decision BV).
	if len(peers) >= 2 {
		right = u.meshButton()
	}

	parts := []fyne.CanvasObject{
		baselined(head, right),
		container.NewGridWrap(tileSize, tiles...),
	}

	if len(peers) == 0 && !pairing {
		parts = append(parts, note("No machines yet. A paired machine can approve for this one, "+
			"or ask it to approve."))
	}

	return container.NewVBox(parts...)
}

// machineTile is a paired machine as its face, its name, and a dot and a
// word for whether it can be reached. A machine that cannot is greyed out.
func (u *UI) machineTile(peer bridge.PeerView) fyne.CanvasObject {
	route := desktop.Route{Name: desktop.RoutePeer, ID: peer.Fingerprint}
	tone := kit.ToneOf(peer.State)

	face := newShapedAvatar(tileFace, tileFace*faceRound)
	face.set(peer.Fingerprint)
	face.setDim(tone == kit.ToneBad)

	name := widget.NewLabelWithStyle(peer.Name, fyne.TextAlignCenter, fyne.TextStyle{Bold: true})
	name.Truncation = fyne.TextTruncateEllipsis

	state := container.NewCenter(kit.NewPill(peer.State))

	content := container.New(kit.TightVBox{},
		kit.Pad(8, 0, 0, 0, face.obj), name, kit.Pad(-homeTuck+6, 6, 0, 0, state))

	return kit.NewListNavRow(content, func() {
		u.navigate(route)
	})
}

// addMachineTile is the last tile, which opens Add a machine.
func (u *UI) addMachineTile() fyne.CanvasObject {
	ring := kit.NewSurface("", theme.ColorNameInputBorder, tileFace*faceRound)
	plus := kit.NewIconView(kit.IconPlus, theme.ColorNamePlaceHolder, 22)
	face := container.NewCenter(container.NewGridWrap(fyne.NewSquareSize(tileFace),
		container.NewStack(ring, container.NewCenter(plus))))

	label := widget.NewLabelWithStyle(desktop.AddMachine, fyne.TextAlignCenter, fyne.TextStyle{})
	label.Importance = widget.LowImportance
	label.SizeName = theme.SizeNameCaptionText

	content := container.New(kit.TightVBox{}, kit.Pad(8, 0, 0, 0, face), label)

	return kit.NewListNavRow(content, func() {
		u.navigate(desktop.Route{Name: desktop.RoutePair})
	})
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

// grantsSection draws the live grants as cards, two to a row, and under
// them, dimmed, the ones that ended in the last day (decision CD): a list
// that emptied the moment a grant ran out went blank exactly when somebody
// looked to see what it had been doing.
func (h *homeView) grantsSection(grants, ended []bridge.GrantSummaryView) fyne.CanvasObject {
	head := container.NewHBox(kit.Subheading(desktop.HomeGrantsHeading))
	parts := []fyne.CanvasObject{head}

	if len(grants) > 0 {
		head.Add(container.NewCenter(kit.NewPill(strconv.Itoa(len(grants)))))

		cards := make([]fyne.CanvasObject, 0, len(grants))

		for _, grant := range grants {
			cards = append(cards, h.grantCard(grant))
		}

		parts = append(parts, container.New(&cardGrid{columns: 2, gap: grantGap}, cards...))
	} else {
		parts = append(parts, note("Nothing running. Approving something “for a "+
			"while” makes a grant, and it is listed here until it ends."))
	}

	if len(ended) > 0 {
		cards := make([]fyne.CanvasObject, 0, len(ended))

		for _, grant := range ended {
			cards = append(cards, h.endedCard(grant))
		}

		parts = append(parts, kit.Gap(grantGap-theme.Padding()),
			kit.Muted(desktop.HomeEndedHeading),
			container.New(&cardGrid{columns: 2, gap: grantGap}, cards...))
	}

	return container.NewVBox(parts...)
}

// endedCard is a promise that no longer answers anything, drawn as its live
// card was but dimmed: the face veiled, the words muted, an empty bar, and
// no buttons, since there is nothing left to extend or revoke. Its title
// still opens what it covered.
func (h *homeView) endedCard(grant bridge.GrantSummaryView) fyne.CanvasObject {
	u := h.u

	face := newShapedAvatar(cardFace, cardFace*faceRound)
	face.set(grant.RequesterFingerprint)
	face.setDim(true)

	title := kit.NewTapLabel(grant.Description, fyne.TextStyle{Bold: true}, func() {
		u.openGrantSheet(grant)
	})
	title.Wrapping = fyne.TextWrapWord
	title.Importance = widget.LowImportance

	where := kit.Muted(desktop.GrantWhere(grant, h.nameOf(grant.RequesterFingerprint, "")))
	where.SizeName = theme.SizeNameCaptionText
	where.Truncation = fyne.TextTruncateEllipsis

	inset := kit.TextInset()

	top := container.NewBorder(nil, nil, kit.Pad(inset-2, 0, inset, 2, container.NewVBox(face.obj)), nil,
		container.New(kit.TightVBox{}, title, kit.Pad(-homeTuck, 0, 0, 0, where)))

	state := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	state.Importance = widget.LowImportance

	if at, err := time.Parse(time.RFC3339, grant.EndedAt); err == nil {
		h.endings = append(h.endings, &endedClock{label: state, at: at, revoked: grant.Revoked})
		state.SetText(desktop.Ended(grant.Revoked, time.Since(at)))
	}

	var uses fyne.CanvasObject

	if grant.UseCount > 0 {
		used := kit.Muted(desktop.UseCount(grant.UseCount))
		used.SizeName = theme.SizeNameCaptionText
		uses = used
	}

	bar := newMeter()
	bar.set(0, theme.ColorNameDisabled)

	pad := cardInset - inset

	return kit.Framed(kit.Pad(pad, cardInset, pad, pad, container.New(kit.TightVBox{},
		top,
		kit.Gap(cardRhythm-inset),
		container.NewBorder(nil, nil, nil, uses, state),
		kit.Pad(-2, 0, inset, inset, bar))))
}

// grantCard is one promise: the face of the machine it is for, what it
// covers, how long it has left on a bar, how often it has been used, and
// Extend and Revoke. Its title opens what it has covered, which stays off
// the card so that the cards in a row keep one height.
func (h *homeView) grantCard(grant bridge.GrantSummaryView) fyne.CanvasObject {
	u := h.u

	face := newShapedAvatar(cardFace, cardFace*faceRound)
	face.set(grant.RequesterFingerprint)

	title := kit.NewTapLabel(grant.Description, fyne.TextStyle{Bold: true}, func() {
		u.openGrantSheet(grant)
	})
	title.Wrapping = fyne.TextWrapWord

	where := kit.Muted(desktop.GrantWhere(grant, h.nameOf(grant.RequesterFingerprint, "")))
	where.SizeName = theme.SizeNameCaptionText
	where.Truncation = fyne.TextTruncateEllipsis

	inset := kit.TextInset()

	// Everything lines up on the text's edge, cardInset in from the card's
	// own: the labels keep TextInset round their text, so the card pads by
	// what is left, and the face, the bar and the buttons, which keep none,
	// are inset by TextInset to meet them.
	top := container.NewBorder(nil, nil, kit.Pad(inset-2, 0, inset, 2, container.NewVBox(face.obj)), nil,
		container.New(kit.TightVBox{}, title, kit.Pad(-homeTuck, 0, 0, 0, where)))

	left := widget.NewLabelWithStyle("", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	left.Importance = widget.HighImportance
	bar := newMeter()

	if grant.RevokePending {
		left.SetText(desktop.RevokePendingWords)
		left.Importance = widget.WarningImportance
		bar.set(1, theme.ColorNameWarning)
	} else if expires, err := time.Parse(time.RFC3339, grant.ExpiresAt); err == nil {
		created, _ := time.Parse(time.RFC3339, grant.CreatedAt)
		h.clocks = append(h.clocks, &grantClock{label: left, bar: bar, created: created, expires: expires})
	} else {
		left.SetText(grant.Expires)
	}

	// Always there, and hidden at zero, so that setUses has a label to
	// move when the first use arrives without the page being built again.
	uses := kit.Muted("")
	uses.SizeName = theme.SizeNameCaptionText
	showUses(uses, grant.UseCount)
	h.uses[grant.ID] = uses

	parts := []fyne.CanvasObject{
		top,
		kit.Gap(cardRhythm - inset),
		container.NewBorder(nil, nil, nil, uses, left),
		kit.Pad(-2, 0, inset, inset, bar),
	}

	// A grant revoked here and not yet delivered is still being kept on
	// the machine holding it: the card says so rather than offering to do
	// again what has been done.
	if grant.RevokePending {
		holder := grant.Delegate
		if holder == "" {
			holder = "The machine holding it"
		}

		parts = append(parts, kit.Pad(cardRhythm, 0, inset, inset, kit.Banner(kit.Wrapped(holder+
			" has not been reached, so it is still signing. It stops the moment "+
			"this instance gets through."))))
	} else {
		parts = append(parts, kit.Pad(cardRhythm, 0, 0, inset, container.NewHBox(layout.NewSpacer(),
			rowButton(desktop.ExtendButton, kit.ButtonSecondary, func() {
				u.openExtendSheet(grant)
			}), u.revokeButton(grant))))
	}

	pad := cardInset - inset

	return kit.Framed(kit.Pad(pad, cardInset, pad, pad, container.New(kit.TightVBox{}, parts...)))
}

// openGrantSheet is a grant opened from its card: when it ends, to the
// minute, and what it has covered.
//
// What it has covered is read from the latest reading rather than from the
// card's copy: the card is not built again when a grant is used (Home's
// stamp leaves the uses out), so its copy lists the uses as they stood when
// Home was last drawn.
func (u *UI) openGrantSheet(grant bridge.GrantSummaryView) {
	grant = latestGrant(u.snap.Instance, grant)

	u.openSheet(grant.Description, func(s *sheet) []fyne.CanvasObject {
		parts := []fyne.CanvasObject{kit.Muted(desktop.GrantEnds(grant))}

		covered := desktop.CoveredOf(grant)

		if covered.Title != "" {
			parts = append(parts, kit.Bold(covered.Title))

			for _, line := range covered.Lines {
				parts = append(parts, kit.Muted(line))
			}
		}

		if covered.Note != "" {
			parts = append(parts, note(covered.Note))
		}

		return parts
	})
}

// latestGrant is grant as the latest reading has it, live or ended, or
// grant itself when the reading no longer lists it.
func latestGrant(in bridge.InstanceView, grant bridge.GrantSummaryView) bridge.GrantSummaryView {
	for _, list := range [][]bridge.GrantSummaryView{in.Grants, in.EndedGrants} {
		for _, g := range list {
			if g.ID == grant.ID {
				return g
			}
		}
	}

	return grant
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
