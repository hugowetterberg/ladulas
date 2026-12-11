package desktopui

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// The approval card, laid out (decision W).
//
// desktop.CardOf composed it, and this decides nothing about it: what is on
// the card, in which group, marked as whose word, is the card's. What is
// decided here is only how each part looks. The order is decision W's: the
// warnings, the four facts a person can check, what the kind's own part
// concludes, the commit's body, the rest of the kind's facts, what the
// requesting machine says under a heading of its own, the pairing's two
// sides, the note a timed promise carries, the change, and everything else
// behind an (i) that starts shut. Card composition stays in
// internal/desktop; a field missing here is added there, with a test.

// infoTitle is the (i)'s row.
const infoTitle = "More about this request"

// cardView is one card, drawn. Use it on the UI goroutine.
type cardView struct {
	obj fyne.CanvasObject

	// info is the (i), and diff the change when there is one.
	info *fold
	diff *diffView
}

// cardOptions say what a card may do beyond being read.
type cardOptions struct {
	// fetch is set while the request is waiting, which is while the
	// machine that asked can still be asked for the rest of its diff.
	fetch bool
	// writeRule writes a rule over the request where the card is, and nil
	// opens a sheet on the main window for it.
	writeRule func(id string)
}

func newCardView(u *UI, card desktop.Card, opts cardOptions) *cardView {
	v := cardView{}

	parts := []fyne.CanvasObject{}

	for _, warning := range card.Warnings {
		parts = append(parts, warningLabel(warning, card.Danger))
	}

	parts = append(parts, leadOf(card.Lead)...)

	for _, verdict := range card.Verdicts {
		parts = append(parts, verdictRow(verdict))
	}

	for _, note := range card.Notes {
		parts = append(parts, kit.Wrapped(note))
	}

	if card.Body != "" {
		// Set like the viewer's <pre>, but wrapped at words: a message is
		// prose, and a horizontal scroll inside a card is a second scroll.
		body := selectableText(card.Body, false)
		body.TextStyle = fyne.TextStyle{Monospace: true}

		parts = append(parts, kit.Framed(kit.Pad(4, 4, 8, 8, withClaim(body, card.BodyClaim))))
	}

	if len(card.Facts) > 0 {
		parts = append(parts, factGrid(card.Facts))
	}

	if len(card.Claims) > 0 {
		parts = append(parts, kit.SectionLabel(card.ClaimsHeading), factGrid(card.Claims))
	}

	if card.Pairing != nil {
		parts = append(parts, pairingParts(card.Pairing)...)
	}

	if card.Trust != nil {
		parts = append(parts, trustParts(card.Trust)...)
	}

	if card.Diff != nil {
		v.diff = newDiffView(u, card.ID, *card.Diff, opts.fetch)
		parts = append(parts, kit.SectionLabel("Changes"), v.diff.obj)
	}

	// A tool request is remembered as a rule, never as a timed promise
	// (decision BC), and the rule is written here, with the request in
	// front of whoever writes it. Only while it is waiting: the live check
	// needs the request.
	if opts.fetch && desktop.IsToolKind(card.Kind) {
		id := card.ID

		parts = append(parts, container.NewHBox(kit.Hyperlink(desktop.WriteRuleLabel, func() {
			if opts.writeRule != nil {
				opts.writeRule(id)

				return
			}

			u.openRuleSheet(id, nil)
		})))
	}

	if len(card.Info) > 0 {
		sections := card.Info

		v.info = newFold(infoTitle, theme.InfoIcon(), func() fyne.CanvasObject {
			return infoParts(sections)
		})

		parts = append(parts, v.info.obj)
	}

	v.obj = container.NewVBox(parts...)

	return &v
}

// leadOf is decision W's four facts: what is asked as the title, what it
// is asked on under it, and which program on which machine with which key.
func leadOf(lead desktop.Lead) []fyne.CanvasObject {
	parts := []fyne.CanvasObject{kit.Heading(lead.What)}

	if lead.On != "" {
		on := selectableText(lead.On, false)
		on.TextStyle = fyne.TextStyle{Bold: true}

		parts = append(parts, on)
	}

	facts := []desktop.Fact{{Label: "Asked by", Value: lead.By(), Claim: lead.ProgramClaim}}
	if lead.Key != "" {
		facts = append(facts, desktop.Fact{Label: "Key", Value: lead.Key})
	}

	return append(parts, factGrid(facts))
}

// warningLabel is one of the core's warnings, red when it is a danger and
// amber otherwise.
func warningLabel(text string, danger bool) fyne.CanvasObject {
	l := kit.Wrapped(text)
	l.TextStyle = fyne.TextStyle{Bold: true}
	l.Importance = widget.WarningImportance

	var icon fyne.Resource = theme.NewWarningThemedResource(theme.WarningIcon())

	if danger {
		l.Importance = widget.DangerImportance
		icon = theme.NewErrorThemedResource(theme.ErrorIcon())
	}

	return container.NewBorder(nil, nil, container.NewVBox(widget.NewIcon(icon)), nil, l)
}

// verdictRow is a conclusion, with a tick when it is the reassuring kind
// and a warning sign when it is not.
func verdictRow(verdict desktop.Verdict) fyne.CanvasObject {
	var icon fyne.Resource = theme.NewWarningThemedResource(theme.WarningIcon())
	if verdict.OK {
		icon = theme.NewSuccessThemedResource(theme.ConfirmIcon())
	}

	text := kit.Wrapped(verdict.Text)
	text.TextStyle = fyne.TextStyle{Bold: true}

	lines := []fyne.CanvasObject{text}

	if verdict.Detail != "" {
		detail := kit.Wrapped(verdict.Detail)
		detail.Importance = widget.LowImportance

		lines = append(lines, detail)
	}

	return container.NewBorder(nil, nil, container.NewVBox(widget.NewIcon(icon)), nil,
		container.New(kit.TightVBox{}, lines...))
}

// pairingParts are the two sides of a pairing. Both fingerprints are on the
// card, in full and selectable, because comparing them is the whole of what
// makes trust on first use trustworthy (§7).
func pairingParts(p *desktop.PairingFacts) []fyne.CanvasObject {
	parts := []fyne.CanvasObject{kit.Wrapped(p.Intro)}

	for _, side := range []desktop.PairingSide{p.Local, p.Remote} {
		name := side.Name
		if name == "" {
			name = "(unnamed)"
		}

		parts = append(parts, kit.Card(nil, container.New(kit.TightVBox{},
			kit.SectionLabel(side.Heading),
			kit.Bold(name),
			selectableText(side.Fingerprint, true))))
	}

	if p.Direction != "" {
		parts = append(parts, factGrid([]desktop.Fact{{Label: "This pairing", Value: p.Direction}}))
	}

	if p.Chosen != "" {
		chosen := kit.Wrapped(p.Chosen)
		chosen.Importance = widget.LowImportance

		parts = append(parts, chosen)
	}

	if p.Warning != "" {
		parts = append(parts, warningLabel(p.Warning, true))
	}

	if len(p.FailedAttempts) > 0 {
		parts = append(parts, factGrid(p.FailedAttempts))
	}

	return parts
}

// trustParts are decision X's note: what a timed promise would take on the
// requester's word, the line saying so, and the fuller account behind a
// fold. It is in the body, the last thing above the answer, because it is
// to be read before a promise is made.
func trustParts(trust *desktop.TrustNote) []fyne.CanvasObject {
	parts := []fyne.CanvasObject{kit.SectionLabel("Approving for a while")}

	if len(trust.Facts) > 0 {
		parts = append(parts, factGrid(trust.Facts))
	}

	note := kit.Wrapped(trust.Note)
	note.Importance = widget.WarningImportance

	parts = append(parts, note)

	if trust.Detail != "" {
		detail := trust.Detail

		parts = append(parts, newFold(trust.DetailTitle, nil, func() fyne.CanvasObject {
			return kit.Wrapped(detail)
		}).obj)
	}

	return parts
}

// infoParts is what is behind the (i), one group at a time.
func infoParts(sections []desktop.InfoSection) fyne.CanvasObject {
	parts := make([]fyne.CanvasObject, 0, len(sections)*3)

	for _, section := range sections {
		parts = append(parts, kit.SectionLabel(section.Title), factGrid(section.Facts))

		if section.Note != "" {
			note := kit.Wrapped(section.Note)
			note.Importance = widget.LowImportance

			parts = append(parts, note)
		}
	}

	return container.NewVBox(parts...)
}

// factGrid lays labelled rows out as two columns, each value selectable and
// each claim marked under its value.
func factGrid(facts []desktop.Fact) fyne.CanvasObject {
	grid := container.New(layout.NewFormLayout())

	for _, fact := range facts {
		grid.Add(kit.Muted(fact.Label))

		value := selectableText(fact.Value, fact.Mono)

		grid.Add(withClaim(value, fact.Claim))
	}

	return grid
}

// withClaim puts the marker for what somebody else told us under a value.
// The marker says whose word it is in words, so that nothing rests on a
// colour.
func withClaim(value fyne.CanvasObject, claim string) fyne.CanvasObject {
	if claim == "" {
		return value
	}

	marker := widget.NewLabelWithStyle(claim, fyne.TextAlignLeading, fyne.TextStyle{Italic: true})
	marker.Importance = widget.WarningImportance
	marker.SizeName = theme.SizeNameCaptionText
	marker.Wrapping = fyne.TextWrapWord

	return container.New(kit.TightVBox{}, value, marker)
}

// selectableText is a value somebody may want to paste somewhere: wrapped
// at words, or anywhere for machine text, which has no words to wrap at.
func selectableText(text string, mono bool) *widget.Label {
	l := widget.NewLabel(text)
	l.Selectable = true
	l.Wrapping = fyne.TextWrapWord

	if mono {
		l.TextStyle = fyne.TextStyle{Monospace: true}
		l.Wrapping = fyne.TextWrapBreak
	}

	return l
}
