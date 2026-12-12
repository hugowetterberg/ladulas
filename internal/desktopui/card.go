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
	// confirm is the tick the approval waits for, drawn where what it
	// confirms is: under a pairing's two fingerprints.
	confirm fyne.CanvasObject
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
		parts = append(parts, factGrid(card.Claims))
	}

	if card.Pairing != nil {
		parts = append(parts, pairingParts(card.Pairing, opts.confirm)...)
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

	if offers := u.strictOffers(card.StrictOffers); offers != nil {
		parts = append(parts, offers)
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
		lines = append(lines, note(verdict.Detail))
	}

	// The icon is level with the verdict's first line, however many lines
	// it wraps to; a one-line bold label is that line's height.
	size := theme.IconInlineSize()

	return kit.Card(nil, container.NewBorder(nil, nil,
		besideHeading(widget.NewIcon(icon), kit.Bold(verdict.Text), size), nil,
		container.New(kit.HeadBody{}, lines...)))
}

// pairingParts are the two sides of a pairing. Both fingerprints are on the
// card, in full and selectable, because comparing them is the whole of what
// makes trust on first use trustworthy (§7).
func pairingParts(p *desktop.PairingFacts, confirm fyne.CanvasObject) []fyne.CanvasObject {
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

	if confirm != nil {
		parts = append(parts, container.NewHBox(confirm))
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

// withClaim marks a value somebody else told us with a warning triangle
// beside it, whose hint says whose word it is. The words used to sit under
// every such value, and on a card that is mostly such values they buried
// what they were about.
func withClaim(value fyne.CanvasObject, claim string) fyne.CanvasObject {
	if claim == "" {
		return value
	}

	return container.NewBorder(nil, nil, nil,
		container.NewVBox(kit.Pad(kit.TextInset(), 0, 4, 0, kit.NewHint(claim)), layout.NewSpacer()), value)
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

// strictOffers is the card's "Make strict…" link (decision BP, step 5): it
// opens, in place, one button per mark the card offers, and each marks at
// once. Marking needs nobody and answers nothing, so it sits beside the
// card's references and never among the decision buttons. Nil when there is
// nothing to offer or no daemon to tell.
func (u *UI) strictOffers(offers []desktop.StrictOffer) fyne.CanvasObject {
	if len(offers) == 0 || u == nil || u.host == nil {
		return nil
	}

	tools := u.host.Tools()
	if tools == nil {
		return nil
	}

	choices := container.NewVBox()
	choices.Hide()

	for _, o := range offers {
		label := o.Label
		if o.Folder {
			label += " and everything in it"
		}

		var b *widget.Button

		b = widget.NewButton(label, func() {
			b.Disable()

			u.act("Marked "+o.Label+" strict.", func() error {
				var err error

				if o.Addr != "" {
					_, _, err = tools.SetVaultStrict(o.Addr, o.Target, true)
				} else {
					_, _, err = tools.SetStrict(o.Target, true)
				}

				return err
			})
		})
		b.Importance = widget.LowImportance
		b.Alignment = widget.ButtonAlignLeading

		choices.Add(b)
	}

	link := kit.Hyperlink(desktop.MakeStrictLabel, func() {
		if choices.Visible() {
			choices.Hide()
		} else {
			choices.Show()
		}
	})

	return container.NewVBox(container.NewHBox(link), choices)
}
