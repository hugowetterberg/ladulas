package desktopui

import (
	"strings"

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
// four facts at the head — what is asked as the title, what it is asked on
// under it, and which machine with which key as one line beside a tile
// saying what kind of request it is — then the warnings, each a tinted
// banner written as a sentence, what the kind's own part concludes as
// tinted bars, the commit's subject and body in a box of their own, the
// rows (the lead's, the kind's, then what the requesting machine says,
// each of those tagged "‹machine› says"), the pairing's two sides, the
// change, and everything else behind an (i) that starts shut. Card
// composition stays in internal/desktop; a field missing here is added
// there, with a test.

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

	parts := []fyne.CanvasObject{cardHeader(card)}

	for _, warning := range card.Warnings {
		parts = append(parts, warningBanner(warning, card.Danger))
	}

	for _, verdict := range card.Verdicts {
		parts = append(parts, verdictRow(verdict))
	}

	for _, note := range card.Notes {
		parts = append(parts, kit.Wrapped(note))
	}

	if box := commitBox(card); box != nil {
		parts = append(parts, box)
	}

	// The lead's rows first, then the kind's own, then what the machine
	// that asked says: decision W's order, under a header that already
	// said the four facts in one line.
	rows := leadFacts(card.Lead)
	rows = append(rows, card.Facts...)
	rows = append(rows, card.Claims...)
	parts = append(parts, factGrid(rows))

	if card.Pairing != nil {
		parts = append(parts, pairingParts(card.Pairing, opts.confirm)...)
	}

	if card.Diff != nil {
		v.diff = newDiffView(u, card.ID, *card.Diff, opts.fetch)
		parts = append(parts, kit.SectionLabel("Changes"), v.diff.obj)
	}

	if actions := u.toolActions(card, opts); actions != nil {
		parts = append(parts, actions)
	}

	if len(card.Info) > 0 {
		sections := card.Info

		v.info = newFold(infoTitle, theme.InfoIcon(), func() fyne.CanvasObject {
			return infoParts(sections)
		})

		parts = append(parts, v.info.obj)
	}

	v.obj = container.New(&gapVBox{gap: cardGap}, parts...)

	return &v
}

// cardGap is the room between a card's blocks.
const cardGap = 14

// gapVBox stacks its objects with a fixed gap between them, leaving out
// the hidden ones.
type gapVBox struct {
	gap float32
}

func (g *gapVBox) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	y := float32(0)

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		h := o.MinSize().Height
		o.Move(fyne.NewPos(0, y))
		o.Resize(fyne.NewSize(size.Width, h))
		y += h + g.gap
	}
}

func (g *gapVBox) MinSize(objs []fyne.CanvasObject) fyne.Size {
	var w, h float32

	n := 0

	for _, o := range objs {
		if !o.Visible() {
			continue
		}

		m := o.MinSize()
		w = max(w, m.Width)
		h += m.Height
		n++
	}

	if n > 1 {
		h += g.gap * float32(n-1)
	}

	return fyne.NewSize(w, h)
}

// kindIcon is the picture in a card's header tile: what kind of thing is
// being asked.
func kindIcon(kind string) string {
	switch kind {
	case "ssh-auth":
		return kit.IconTerminal
	case "git-sign":
		return kit.IconCommit
	case "sshsig", "opaque-sign":
		return kit.IconPen
	case "pairing":
		return kit.IconLink
	case "tool-use":
		return kit.IconPlug
	case "secret-resolution":
		return kit.IconKey
	case "strict-lift":
		return kit.IconLock
	}

	return kit.IconKey
}

// cardHeader is decision W's four facts at the head of the card: what is
// asked as the title, what it is asked on under it, and the machine and the
// key as one line, beside a tile saying what kind of request it is. A
// commit's subject is in the commit's own box instead.
func cardHeader(card desktop.Card) fyne.CanvasObject {
	tile := container.NewGridWrap(fyne.NewSquareSize(44), container.NewStack(
		kit.NewSurface(kit.ColorNameTint, "", 12),
		container.NewCenter(kit.NewIconView(kindIcon(card.Kind), theme.ColorNamePrimary, 22))))

	lines := []fyne.CanvasObject{kit.Heading(card.Lead.What)}

	if card.Lead.On != "" && !isCommit(card) {
		on := selectableText(card.Lead.On, false)
		on.TextStyle = fyne.TextStyle{Bold: true}

		lines = append(lines, on)
	}

	lines = append(lines, byline(card.Byline))

	return container.NewBorder(nil, nil, container.NewVBox(kit.Pad(4, 0, 0, 0, tile)), nil,
		container.New(kit.TightVBox{}, lines...))
}

// byline is the header's who and which key, the names strong.
func byline(runs []desktop.Run) fyne.CanvasObject {
	segments := make([]widget.RichTextSegment, 0, len(runs))

	for _, run := range runs {
		style := widget.RichTextStyle{Inline: true, ColorName: theme.ColorNamePlaceHolder}
		if run.Strong {
			style.ColorName = theme.ColorNameForeground
			style.TextStyle = fyne.TextStyle{Bold: true}
		}

		segments = append(segments, &widget.TextSegment{Text: run.Text, Style: style})
	}

	rt := widget.NewRichText(segments...)
	rt.Wrapping = fyne.TextWrapWord

	return rt
}

// isCommit says the card is a commit or a tag with its message, which is
// drawn in a box of its own.
func isCommit(card desktop.Card) bool {
	return card.Kind == "git-sign" && card.Lead.On != ""
}

// commitBox is a commit's subject and body together, as git shows them,
// the body in the fixed-width face it was written in. Nil for anything
// that is not a commit with a message.
func commitBox(card desktop.Card) fyne.CanvasObject {
	if !isCommit(card) {
		return nil
	}

	subject := selectableText(card.Lead.On, false)
	subject.TextStyle = fyne.TextStyle{Bold: true}
	subject.SizeName = theme.SizeNameSubHeadingText

	lines := []fyne.CanvasObject{withClaim(subject, card.BodyTag, card.BodyClaim)}

	if card.Body != "" {
		// Set like the viewer's <pre>, but wrapped at words: a message is
		// prose, and a horizontal scroll inside a card is a second scroll.
		body := selectableText(card.Body, false)
		body.TextStyle = fyne.TextStyle{Monospace: true}

		lines = append(lines, body)
	}

	return container.NewStack(kit.NewSurface(theme.ColorNameBackground, kit.ColorNameBorder, 10),
		kit.Pad(6, 6, 6, 6, container.New(kit.TightVBox{}, lines...)))
}

// leadFacts are the lead's rows: which program on which machine asked, and
// with which key.
func leadFacts(lead desktop.Lead) []desktop.Fact {
	facts := []desktop.Fact{{Label: "Asked by", Value: lead.By(), Claim: lead.ProgramClaim, Tag: lead.ProgramTag}}
	if lead.Key != "" {
		facts = append(facts, desktop.Fact{Label: "Key", Value: lead.Key})
	}

	return facts
}

// notice is a tinted panel with an icon by its first line: a warning, a
// danger, a verdict.
func notice(fill, edge fyne.ThemeColorName, icon fyne.CanvasObject, lines ...fyne.CanvasObject) fyne.CanvasObject {
	return container.NewStack(kit.NewSurface(fill, edge, 10),
		kit.Pad(2, 2, 6, 6, container.NewBorder(nil, nil,
			container.NewVBox(kit.Pad(9, 0, 0, 0, icon)), nil,
			container.New(kit.TightVBox{}, lines...))))
}

// noticeText is a notice's words in its colour, the lead strong.
func noticeText(lead, rest string, colour fyne.ThemeColorName) *widget.RichText {
	segments := []widget.RichTextSegment{&widget.TextSegment{Text: lead, Style: widget.RichTextStyle{
		Inline: true, ColorName: colour, TextStyle: fyne.TextStyle{Bold: true},
	}}}

	if rest != "" {
		segments = append(segments, &widget.TextSegment{Text: " " + rest, Style: widget.RichTextStyle{
			Inline: true, ColorName: colour,
		}})
	}

	rt := widget.NewRichText(segments...)
	rt.Wrapping = fyne.TextWrapWord

	return rt
}

// asSentences is a warning as the sentences it should be read as: begun
// with a capital and ended with a stop, the first sentence apart from the
// rest so that it can lead.
func asSentences(text string) (lead, rest string) {
	text = strings.TrimSpace(sentence(text))
	if text == "" {
		return "", ""
	}

	if !strings.HasSuffix(text, ".") && !strings.HasSuffix(text, "!") && !strings.HasSuffix(text, "?") {
		text += "."
	}

	if i := strings.Index(text, ". "); i >= 0 {
		return text[:i+1], sentence(strings.TrimSpace(text[i+2:]))
	}

	return text, ""
}

// warningLabel is a warning set as a line with an icon, which the pages
// use; a card's warnings are banners (warningBanner).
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

// warningBanner is one of the core's warnings, in red when it is a danger
// and amber otherwise, written as the sentence it is.
func warningBanner(text string, danger bool) fyne.CanvasObject {
	fill, edge, words := kit.ColorNameWarnTint, kit.ColorNameWarnBorder, kit.ColorNameWarnText
	icon := kit.NewIconView(kit.IconAlert, theme.ColorNameWarning, 18)

	if danger {
		fill, edge, words = kit.ColorNameDangerTint, kit.ColorNameDangerBorder, kit.ColorNameDangerText
		icon = kit.NewIconView(kit.IconAlert, theme.ColorNameError, 18)
	}

	lead, rest := asSentences(text)

	return notice(fill, edge, icon, noticeText(lead, rest, words))
}

// verdictRow is a conclusion: a green bar with a tick when it is the
// reassuring kind, an amber one with a warning sign when it is not.
func verdictRow(verdict desktop.Verdict) fyne.CanvasObject {
	fill, edge, words := kit.ColorNameGoodTint, fyne.ThemeColorName(""), kit.ColorNameGoodText
	icon := kit.NewIconView(kit.IconCheck, theme.ColorNameSuccess, 16)

	if !verdict.OK {
		fill, edge, words = kit.ColorNameWarnTint, kit.ColorNameWarnBorder, kit.ColorNameWarnText
		icon = kit.NewIconView(kit.IconAlert, theme.ColorNameWarning, 16)
	}

	lines := []fyne.CanvasObject{noticeText(sentence(verdict.Text), "", words)}

	if verdict.Detail != "" {
		lines = append(lines, note(verdict.Detail))
	}

	return notice(fill, edge, icon, lines...)
}

// pairingParts are the two sides of a pairing. Both fingerprints are on the
// card, in full and selectable, because comparing them is the whole of what
// makes trust on first use trustworthy (§7).
func pairingParts(p *desktop.PairingFacts, confirm fyne.CanvasObject) []fyne.CanvasObject {
	parts := []fyne.CanvasObject{kit.Wrapped(p.Intro)}

	sides := make([]fyne.CanvasObject, 0, 2)

	for _, side := range []desktop.PairingSide{p.Local, p.Remote} {
		name := side.Name
		if name == "" {
			name = "(unnamed)"
		}

		fingerprint := container.NewStack(kit.NewSurface(kit.ColorNameSidebar, "", 6),
			selectableText(side.Fingerprint, true))

		sides = append(sides, container.NewStack(
			kit.NewSurface(theme.ColorNameBackground, kit.ColorNameBorder, 12),
			kit.Pad(4, 6, 4, 4, container.New(kit.TightVBox{},
				kit.SectionLabel(side.Heading),
				kit.Bold(name),
				fingerprint))))
	}

	parts = append(parts, container.NewGridWithColumns(2, sides...))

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
		parts = append(parts, warningBanner(p.Warning, true))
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
// each claim tagged beside its value.
func factGrid(facts []desktop.Fact) fyne.CanvasObject {
	grid := container.New(layout.NewFormLayout())

	for _, fact := range facts {
		grid.Add(kit.Muted(fact.Label))

		value := selectableText(fact.Value, fact.Mono)

		grid.Add(withClaim(value, fact.Tag, fact.Claim))
	}

	return grid
}

// withClaim tags a value somebody else told us, right after it: whose word
// it is in two or three words ("headless says"), and the whole of it when
// the tag is asked. It was a lone warning triangle until 2026-12-12, and
// before that the words under every such value, which on a card that is
// mostly such values buried what they were about.
func withClaim(value *widget.Label, tag, claim string) fyne.CanvasObject {
	if claim == "" {
		return value
	}

	if tag == "" {
		tag = "its word"
	}

	return container.New(&afterText{}, value, kit.NewTagHint(tag, claim))
}

// afterText lays a label out as wide as its text needs, up to the room
// there is, with what follows it right after: a tag beside a value rather
// than at the far end of the column.
type afterText struct{}

func (afterText) natural(objs []fyne.CanvasObject) float32 {
	label, ok := objs[0].(*widget.Label)
	if !ok {
		return objs[0].MinSize().Width
	}

	return fyne.MeasureText(label.Text, theme.TextSize(), label.TextStyle).Width + 2*theme.InnerPadding() + 2
}

func (a *afterText) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	value, tag := objs[0], objs[1]
	ts := tag.MinSize()

	w := min(a.natural(objs), size.Width-ts.Width-4)
	value.Resize(fyne.NewSize(w, size.Height))
	value.Move(fyne.NewPos(0, 0))

	// Level with the label's first line.
	line := fyne.MeasureText("M", theme.TextSize(), fyne.TextStyle{}).Height + 2*theme.InnerPadding()
	tag.Move(fyne.NewPos(w+4, (line-ts.Height)/2))
	tag.Resize(ts)
}

func (a *afterText) MinSize(objs []fyne.CanvasObject) fyne.Size {
	value, tag := objs[0].MinSize(), objs[1].MinSize()

	return fyne.NewSize(value.Width+tag.Width+4, max(value.Height, tag.Height))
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

// toolActions is what a tool request's card offers besides an answer: a
// rule for requests like it (decision BC), and the "Make strict…" marks
// (decision BP, step 5), which open in place, one button per mark, each
// marking at once. Marking needs nobody and answers nothing, so these sit
// in the card and never among the decision buttons. Nil when there is
// nothing to offer.
func (u *UI) toolActions(card desktop.Card, opts cardOptions) fyne.CanvasObject {
	var links []fyne.CanvasObject

	// A tool request is remembered as a rule, never as a timed promise
	// (decision BC), and the rule is written here, with the request in
	// front of whoever writes it. Only while it is waiting: the live check
	// needs the request.
	if opts.fetch && desktop.IsToolKind(card.Kind) {
		id := card.ID

		links = append(links, kit.Hyperlink(desktop.WriteRuleLabel, func() {
			if opts.writeRule != nil {
				opts.writeRule(id)

				return
			}

			u.openRuleSheet(id, nil)
		}))
	}

	choices := u.strictOffers(card.StrictOffers)
	if choices != nil {
		links = append([]fyne.CanvasObject{kit.Hyperlink(desktop.MakeStrictLabel, func() {
			kit.ShowIf(choices, !choices.Visible())
		})}, links...)
	}

	if len(links) == 0 {
		return nil
	}

	parts := []fyne.CanvasObject{container.NewHBox(links...)}
	if choices != nil {
		parts = append(parts, choices)
	}

	return container.NewVBox(parts...)
}

// strictOffers is one button per mark the card offers, hidden until "Make
// strict…" opens them. Nil when there is nothing to offer or no daemon to
// tell.
func (u *UI) strictOffers(offers []desktop.StrictOffer) *fyne.Container {
	if len(offers) == 0 || u == nil || u.host == nil {
		return nil
	}

	tools := u.host.Tools()
	if tools == nil {
		return nil
	}

	choices := container.NewHBox()
	choices.Hide()

	for _, o := range offers {
		label := o.Label
		if o.Folder {
			label += " and everything in it"
		}

		var b *kit.Button

		b = kit.NewButton(label, kit.ButtonSecondary, func() {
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
		b.Height = 30

		choices.Add(b)
	}

	return choices
}
