package desktop

import (
	"fmt"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The approval card, composed (decision W).
//
// Everything the window shows about a request is decided here and laid out
// elsewhere: the layer that draws it gets a Card and decides nothing. That is
// §5's rule carried one step further than the viewer took it. What is shown
// beside a signature is parsed once, in Go, on the far side of the bridge;
// what is put where on the card is decided once, here, and the toolkit is
// not a second chance to disagree about either.
//
// The card is decision W in full. It leads with the four facts a person can
// check — what is asked, on what, by which program on which machine, with
// which key. The kind's own part carries verdicts rather than the material
// they were reached from. Everything else — fingerprints, host keys,
// digests, algorithms, pids, session numbers, the process chain, a commit's
// tree, parents, extra headers, committer and remote URL — is in Info,
// which the window puts behind an (i). None of it is dropped: each is the
// answer to a question asked afterwards.

// The claim markers: what a row the requester told us says when asked where
// it came from.
const (
	// Asserted is the marker for a claim from the machine that asked when
	// nothing more particular can be said.
	Asserted = "Reported by the machine that asked. Nothing here can check it."
	// Unchecked is the marker for what a commit says when the commit could
	// not be checked against the bytes being signed.
	Unchecked = "Not checked against the bytes being signed."
)

// Card is one request, composed for drawing.
type Card struct {
	ID   string
	Kind string
	// CreatedAt is when it started waiting, as the bridge rendered it.
	CreatedAt string

	Lead Lead
	// Byline is the lead's who and which key as the one line under the
	// title: "from guppy with the key work". The names are the strong
	// runs. The same facts are in the rows below it; the line is what is
	// read first.
	Byline []Run

	// Warnings are the core's, drawn red when Danger and amber otherwise.
	Warnings []string
	Danger   bool

	// Verdicts are what the kind's own part concludes: whether a host is
	// known, whether a commit was checked.
	Verdicts []Verdict
	// Notes are sentences that are neither a verdict nor a fact: where a
	// pairing's purpose was decided, that the code carried the identity.
	Notes []string

	// Body is a commit's message with its subject taken off, split in Go
	// (bridge.GitView.Body). Never the raw message: the subject is already
	// the card's lead, and a commit that is only a subject has no body.
	Body string
	// BodyClaim marks the body when the commit was not checked, and is
	// empty when it was; BodyTag is that in a few words (Fact.Tag).
	BodyClaim string
	BodyTag   string

	// Facts are the kind's own rows: a commit's author, a signature's
	// namespace, the details of a kind with no card of its own.
	Facts []Fact
	// Claims are what the requesting machine says about the request — a
	// commit's repository and branch — after the facts. Every one is
	// marked as a claim.
	Claims []Fact

	// Pairing is the two sides of a trust change, for a pairing.
	Pairing *PairingFacts

	// Diff is the change behind a commit, when the requester sent one.
	Diff *bridge.DiffView

	// Trust is the note a timed promise carries when it would rest on
	// something the requester only asserted (decision X). It goes in the
	// body, last above the answer: it is prose to read before making a
	// promise, not a control.
	Trust *TrustNote

	// Info is what W puts behind the (i).
	Info []InfoSection

	// StrictOffers are the marks a person may set from the card (decision
	// BP, step 5): each secret or Vault path the request hands over that is
	// not strict yet, and the folder it is in. Marking needs nobody, so
	// these are links beside the card, not answers to it.
	StrictOffers []StrictOffer

	Answer AnswerModel
}

// Lead is decision W's four facts.
type Lead struct {
	// What is being asked: the core's title for it.
	What string
	// On what: the destination, the commit's subject. Empty when the kind
	// names nothing.
	On string
	// Program is what asked — the editor, the terminal window — rather than
	// the helper at the socket, which is `ssh` whoever ran it (decision U).
	// Empty when the requester did not say.
	Program string
	// ProgramClaim marks Program when another machine reported it, and
	// ProgramTag is that in a few words (Fact.Tag).
	ProgramClaim string
	ProgramTag   string
	// Machine is the machine that asked.
	Machine string
	// Key is the key the request would use, by name. Empty when it names
	// none.
	Key string
}

// By is the program and the machine as one line: "kitty on guppy".
func (l Lead) By() string {
	if l.Program == "" {
		return l.Machine
	}

	return l.Program + " on " + l.Machine
}

// Run is a piece of a line, set strong or not.
type Run struct {
	Text   string
	Strong bool
}

// Verdict is a conclusion the card states, and whether it is the reassuring
// kind.
type Verdict struct {
	OK     bool
	Text   string
	Detail string
}

// Fact is one labelled row.
type Fact struct {
	Label string
	Value string
	// Mono says the value is machine text — a fingerprint, a path — and is
	// set in a fixed-width face.
	Mono bool
	// Claim is the marker for a value the requester told us, saying whose
	// word it is. Empty for a value checked on this side.
	Claim string
	// Tag is the claim in two or three words, for the tag drawn beside the
	// value: "headless says", "unchecked". The window shows Claim when
	// somebody asks the tag what it means. Empty when Claim is.
	Tag string
}

// InfoSection is one group of what is behind the (i).
type InfoSection struct {
	Title string
	Facts []Fact
	// Note is a sentence under the group, when it needs one.
	Note string
}

// PairingFacts are the two sides of a pairing. Both fingerprints are on the
// card, because that is the whole of what makes trust on first use
// trustworthy: the two machines show the same pair and the people in front
// of them agree they match (§7).
type PairingFacts struct {
	// Intro is who started it and what to compare.
	Intro string
	// Local and Remote are this instance and the other one.
	Local  PairingSide
	Remote PairingSide
	// Direction is what the pairing is for, in trust.Describe's words.
	Direction string
	// Chosen is where that was decided (decision AD).
	Chosen string
	// KeyFromCode says the code carried the other side's identity, so there
	// is nothing to compare by hand.
	KeyFromCode bool
	// Warning is said when attempts at the code failed first (decision AV),
	// and FailedAttempts are those attempts.
	Warning        string
	FailedAttempts []Fact
}

// PairingSide is one machine in a pairing.
type PairingSide struct {
	Heading     string
	Name        string
	Fingerprint string
}

// TrustNote is decision X's note: the facts a promise would take on the
// requester's word, the line saying so, and the fuller account behind a
// disclosure titled DetailTitle.
type TrustNote struct {
	Facts       []Fact
	Note        string
	Detail      string
	DetailTitle string
}

// AnswerModel is the footer: which buttons, worded how, and which has focus.
type AnswerModel struct {
	// Approve is the plain yes, and is empty on a grant-only request, which
	// has nothing for "approve once" to be an approval of (decision AO).
	Approve string
	Deny    string
	// GrantOnly says the timed answers are the approval, and are drawn
	// beside Deny in the affirmative colour.
	GrantOnly bool
	// Grant is what "approve for a while" may be, for NewGrantModel. Nil
	// when nothing may be promised — a pairing, a kind no grant covers.
	Grant *bridge.GrantOffer
	// Focus is the button that has the keyboard, which is whichever one is
	// actually there.
	Focus string

	// Arm is how long the default answer takes to arm (decision BT).
	Arm time.Duration
	// EnterAnswers says Enter may give the default answer once it is
	// armed. It may not on a pairing, which is agreed to with a click.
	EnterAnswers bool
	// Confirm is a tick the approval waits for: on a pairing, that the
	// other machine shows the same two fingerprints. Empty when there is
	// none.
	Confirm string
	// Hint is said beside the answer buttons from the start, when there is
	// something to say about them: that a pairing takes a click.
	Hint string
}

// The answer buttons, for AnswerModel.Focus. FocusConfirm is the tick, on a
// card whose approval waits for one: a stray Enter or Space landing there
// answers nothing.
const (
	FocusApprove = "approve"
	FocusDeny    = "deny"
	FocusConfirm = "confirm"
)

// CardOf composes the card for a request.
func CardOf(view bridge.RequestView) Card {
	card := Card{
		ID:        view.ID,
		Kind:      view.Kind,
		CreatedAt: view.CreatedAt,
		Lead:      leadOf(view),
		Warnings:  view.Warnings,
		Danger:    view.Danger,
		Answer:    answerOf(view),
	}

	switch view.Kind {
	case "git-sign":
		// A signature through the plain agent socket arrives with nothing
		// but a digest — no object, no message, no diff (§5). It is still a
		// git signature, and what can be drawn for it is what any
		// signature has.
		if view.Git != nil {
			gitCard(&card, view)
		} else {
			sshsigCard(&card, view)
		}
	case "ssh-auth":
		sshAuthCard(&card, view)
	case "sshsig":
		sshsigCard(&card, view)
	case "opaque-sign":
		opaqueCard(&card, view)
	case "pairing":
		pairingCard(&card, view)
	case "tool-use", "secret-resolution":
		toolCard(&card, view)
	default:
		// The rendered details, for a kind with no card of its own. Every
		// kind that has one draws these facts better, and drew them twice
		// until they were narrowed to the fallback they always were.
		for _, detail := range view.Details {
			card.Facts = appendFact(card.Facts, Fact{
				Label: detail.Label,
				Value: detail.Value,
				Claim: claimIf(detail.Asserted, claimedBy(view)),
			})
		}
	}

	if view.Grant != nil && view.Grant.Trust != nil {
		card.Trust = trustOf(view.Grant.Trust)
	}

	card.Info = append(card.Info, keyInfo(view)...)
	card.Info = append(card.Info, originInfo(view)...)
	card.Info = append(card.Info, requestInfo(view))

	card.Byline = bylineOf(card.Lead)
	tagClaims(&card, view)

	return card
}

// bylineOf is the line under the title: which machine asked, and with
// which key. The program is left to the rows, where its claim is marked;
// the machine and the key are what the line is for.
func bylineOf(lead Lead) []Run {
	line := []Run{{Text: "from "}, {Text: lead.Machine, Strong: true}}

	if lead.Key != "" {
		line = append(line, Run{Text: " with the key "}, Run{Text: lead.Key, Strong: true})
	}

	return line
}

// tagClaims gives every claim on the card its tag: whose word it is, in the
// two or three words a tag beside a value has room for.
func tagClaims(card *Card, view bridge.RequestView) {
	tag := func(claim string) string {
		switch claim {
		case "":
			return ""
		case Unchecked:
			return "unchecked"
		}

		if who := view.Requester; who != nil && !who.Local && who.Name != "" {
			return who.Name + " says"
		}

		if card.Lead.Machine != "" && strings.Contains(claim, card.Lead.Machine) {
			return card.Lead.Machine + " says"
		}

		return "its word"
	}

	facts := func(list []Fact) {
		for i := range list {
			list[i].Tag = tag(list[i].Claim)
		}
	}

	facts(card.Facts)
	facts(card.Claims)

	for i := range card.Info {
		facts(card.Info[i].Facts)
	}

	if card.Trust != nil {
		facts(card.Trust.Facts)
	}

	if card.Pairing != nil {
		facts(card.Pairing.FailedAttempts)
	}

	card.Lead.ProgramTag = tag(card.Lead.ProgramClaim)
	card.BodyTag = tag(card.BodyClaim)
}

func leadOf(view bridge.RequestView) Lead {
	lead := Lead{
		What:    view.Title,
		On:      view.Subject,
		Machine: machineOf(view.Requester),
	}

	if who := view.Requester; who != nil {
		lead.Program = who.App

		if lead.Program != "" && !who.Local {
			lead.ProgramClaim = claimedBy(view)
		}
	}

	if view.Key != nil {
		lead.Key = keyLabel(*view.Key)
	}

	return lead
}

func machineOf(who *bridge.RequesterView) string {
	switch {
	case who == nil:
		return "an unnamed machine"
	case who.Name != "":
		return who.Name
	case who.Local:
		return "this machine"
	default:
		return "another machine"
	}
}

func keyLabel(key bridge.KeyView) string {
	switch {
	case key.Label == "":
		return key.Fingerprint
	case key.Comment != "":
		return key.Label + " (" + key.Comment + ")"
	default:
		return key.Label
	}
}

// claimedBy is the marker for something the requester told us, naming it
// when it is another machine.
func claimedBy(view bridge.RequestView) string {
	if who := view.Requester; who != nil && !who.Local && who.Name != "" {
		return "Reported by " + who.Name + ". Nothing here can check it."
	}

	return Asserted
}

func claimIf(asserted bool, marker string) string {
	if !asserted {
		return ""
	}

	return marker
}

func answerOf(view bridge.RequestView) AnswerModel {
	answer := AnswerModel{
		Approve:   "Approve once",
		Deny:      "Deny",
		GrantOnly: view.GrantOnly,
		Grant:     view.Grant,
		Focus:     FocusApprove,

		Arm:          ArmTimeOf(view),
		EnterAnswers: true,
	}

	// A pairing is answered once and for good, so it is worded as what it
	// does rather than as an approval with a length left off. Comparing the
	// fingerprints is the whole of what makes it trustworthy (§7), so the
	// yes waits for a tick saying they were compared, and is a click:
	// Enter never pairs (decision BT).
	if view.Kind == "pairing" {
		answer.Approve = "Pair"
		answer.Deny = "Don’t pair"
		answer.EnterAnswers = false
		answer.Hint = PairByClick
		answer.Focus = FocusConfirm

		other := "The other machine"
		if view.Pairing != nil && view.Pairing.Name != "" {
			other = view.Pairing.Name
		}

		answer.Confirm = other + " shows the same two fingerprints"
	}

	// A grant request has an offer and nothing else: it carries no payload,
	// and a yes with no length on it is refused by the daemon (decision AO).
	// Focus goes to the button that is there.
	if view.GrantOnly {
		answer.Approve = ""
		answer.Focus = FocusDeny
	}

	return answer
}

// The commit -------------------------------------------------------------

func gitCard(card *Card, view bridge.RequestView) {
	git := view.Git

	what := "commit"
	if git.ObjectType == "tag" {
		what = "tag"
	}

	if git.Verified {
		card.Verdicts = append(card.Verdicts, Verdict{
			OK: true,
			Text: "The " + what + " was checked against the bytes being " +
				"signed",
		})
	} else {
		card.Verdicts = append(card.Verdicts, Verdict{
			Text: "The " + what + " could not be checked against the " +
				"bytes being signed",
			Detail: git.VerificationError,
		})
	}

	// Everything parsed out of the object is proven when the object was
	// checked, and one more claim when it was not.
	unchecked := claimIf(!git.Verified, Unchecked)

	card.Body = git.Body
	if card.Body != "" {
		card.BodyClaim = unchecked
	}

	card.Facts = appendFact(card.Facts,
		Fact{Label: "Operation", Value: git.Operation},
		Fact{Label: "Author", Value: identity(git.Author), Claim: unchecked},
		Fact{Label: "Tagger", Value: identity(git.Tagger), Claim: unchecked},
		Fact{Label: "Tag", Value: git.Tag, Claim: unchecked})

	// The requesting machine's word for it, each value marked as such,
	// because that is the distinction the whole prompt turns on (§5). It
	// had a heading of its own as well, which said again what the marks
	// say. The remote URL is not one of them: it says what the repository
	// already said, and is behind the (i).
	claimed := claimedBy(view)

	card.Claims = appendFact(card.Claims,
		Fact{Label: "Repository", Value: git.Repository, Mono: true, Claim: claimed},
		Fact{Label: "Project", Value: git.Project, Claim: claimed},
		Fact{Label: "Branch", Value: git.Branch, Claim: claimed})

	// The synced project is better context than a path, and no more than
	// that: the approver's copy came from the asker (decision BK).
	if git.ProjectCaution != "" {
		card.Notes = append(card.Notes, git.ProjectCaution)
	}

	card.Diff = git.Diff

	object := InfoSection{Title: "The object"}

	object.Facts = appendFact(object.Facts,
		Fact{Label: "Object", Value: git.ObjectType},
		Fact{Label: "Committer", Value: identity(git.Committer), Claim: unchecked},
		Fact{Label: "Remote", Value: git.OriginURL, Mono: true, Claim: claimed},
		Fact{Label: "Tagged object", Value: git.TaggedObject, Mono: true, Claim: unchecked},
		Fact{Label: "Tagged type", Value: git.TaggedType, Claim: unchecked},
		Fact{Label: "Tree", Value: git.Tree, Mono: true, Claim: unchecked})

	for _, parent := range git.Parents {
		object.Facts = appendFact(object.Facts,
			Fact{Label: "Parent", Value: parent, Mono: true, Claim: unchecked})
	}

	for _, header := range git.ExtraHeaders {
		object.Facts = appendFact(object.Facts,
			Fact{Label: header.Name, Value: header.Value, Mono: true, Claim: unchecked})
	}

	card.Info = appendSection(card.Info, object)
}

// identity is an author, committer or tagger as one line.
func identity(who *bridge.IdentityView) string {
	if who == nil {
		return ""
	}

	var parts []string

	switch {
	case who.Name != "" && who.Email != "":
		parts = append(parts, fmt.Sprintf("%s <%s>", who.Name, who.Email))
	case who.Name != "" || who.Email != "":
		parts = append(parts, who.Name+who.Email)
	}

	if who.Time != "" {
		when := who.Time

		if who.Timezone != "" {
			when += " " + who.Timezone
		}

		parts = append(parts, when)
	}

	return strings.Join(parts, ", ")
}

// The login ----------------------------------------------------------------

// sshAuthCard is two verdicts: whether the host is one this machine has seen
// before, and whether the signature would only work for that host. Where it
// is going and as whom are the lead; the host key is behind the (i), since
// it is what somebody checks when the verdict surprises them and not what
// tells them to be surprised.
func sshAuthCard(card *Card, view bridge.RequestView) {
	auth := view.SSHAuth
	if auth == nil {
		return
	}

	// With no host key there is no host to have a verdict about, and the
	// core has already said so in a warning.
	if auth.HostKey != "" {
		verdict := Verdict{
			OK:   auth.Known,
			Text: "This host is not in known_hosts",
		}

		if auth.Known {
			verdict.Text = "A host this machine has connected to before"
		}

		card.Verdicts = append(card.Verdicts, verdict)

		// Saying nothing when it is bound is deliberate: a line that is
		// there every time is a line nobody reads the day it changes.
		if !auth.Bound {
			card.Verdicts = append(card.Verdicts, Verdict{
				Text: "Not bound to this host — the same signature would " +
					"open any host that accepts this key",
			})
		}
	}

	for _, hop := range auth.Path {
		card.Facts = appendFact(card.Facts, Fact{Label: "Through", Value: hop})
	}

	host := InfoSection{Title: "The host"}

	binding := "not bound to a destination"
	if auth.Bound {
		binding = "bound to this destination"
	}

	host.Facts = appendFact(host.Facts,
		Fact{Label: "Destination", Value: auth.Destination},
		Fact{Label: "User name", Value: auth.Username},
		Fact{Label: "Host key", Value: auth.HostKey, Mono: true},
		Fact{Label: "Known hosts", Value: auth.KnownHosts},
		Fact{Label: "Binding", Value: binding})

	if auth.Forwarded {
		host.Facts = appendFact(host.Facts, Fact{Label: "Agent", Value: "forwarded"})
	}

	for _, hop := range auth.Path {
		host.Facts = appendFact(host.Facts, Fact{Label: "Via", Value: hop, Mono: true})
	}

	card.Info = appendSection(card.Info, host)
}

// The other signatures -----------------------------------------------------

// sshsigCard is a signature that is not a commit, and a commit signature
// that arrived with nothing but a digest. The namespace is the whole of what
// is knowable — what the signature will count as — and the digest is behind
// the (i): it is what makes the request different from every other one and
// exactly what nobody can recognise.
func sshsigCard(card *Card, view bridge.RequestView) {
	sig := view.Sshsig
	if sig == nil {
		return
	}

	card.Facts = appendFact(card.Facts,
		Fact{Label: "Namespace", Value: sig.Namespace, Mono: true})

	section := InfoSection{Title: "The signature"}

	section.Facts = appendFact(section.Facts,
		Fact{Label: "Namespace", Value: sig.Namespace},
		Fact{Label: "Hash", Value: sig.HashAlgorithm},
		Fact{Label: "Digest", Value: sig.Digest, Mono: true})

	card.Info = appendSection(card.Info, section)
}

// opaqueCard is a payload that classified as nothing, which is exactly when
// the person answering should be told the least is known.
func opaqueCard(card *Card, view bridge.RequestView) {
	opaque := view.Opaque
	if opaque == nil {
		return
	}

	card.Verdicts = append(card.Verdicts, Verdict{
		Text:   "Nothing about this payload could be worked out",
		Detail: opaque.Reason,
	})

	section := InfoSection{Title: "The payload"}

	if opaque.Length > 0 {
		section.Facts = appendFact(section.Facts,
			Fact{Label: "Length", Value: fmt.Sprintf("%d bytes", opaque.Length)})
	}

	section.Facts = appendFact(section.Facts,
		Fact{Label: "Digest", Value: opaque.Digest, Mono: true})

	card.Info = appendSection(card.Info, section)
}

// The pairing --------------------------------------------------------------

func pairingCard(card *Card, view bridge.RequestView) {
	pairing := view.Pairing
	if pairing == nil {
		return
	}

	facts := &PairingFacts{
		Intro: "This machine was asked to pair. Both machines should be " +
			"showing the same two fingerprints.",
		Local: PairingSide{
			Heading:     "This instance",
			Name:        pairing.LocalName,
			Fingerprint: pairing.LocalFingerprint,
		},
		Remote: PairingSide{
			Heading:     "The other instance",
			Name:        pairing.Name,
			Fingerprint: pairing.Fingerprint,
		},
		Direction:   pairing.Direction,
		Chosen:      "You chose what this pairing is for when you displayed the code.",
		KeyFromCode: pairing.KeyFromCode,
	}

	// Where the purpose was decided, which is the half a reader cannot work
	// out from the sentence: the machine displaying the code chooses for
	// both sides, so the side that used one has only a pairing to decline
	// and ask for again (decision AD).
	if pairing.InitiatedLocally {
		other := pairing.Name
		if other == "" {
			other = "The other machine"
		}

		facts.Intro = "You started this pairing. Both machines should now " +
			"be showing the same two fingerprints."
		facts.Chosen = other + " chose what this pairing is for when it " +
			"displayed the code. Changing it means pairing again."
	}

	switch {
	case pairing.IntroducedBy != "":
		// No code was displayed or typed: the key is the introducer's word
		// (decision BV), and what there is to check is that the introducer is
		// a machine this one trusts and the other machine is one expected.
		facts.Intro = pairing.IntroducedBy + " introduced this machine. " +
			"There is no code: its fingerprint is the one " +
			pairing.IntroducedBy + " has for it."
		facts.Chosen = pairing.IntroducedBy + " chose what this pairing is " +
			"for, from what each machine is to it."
		facts.KeyFromCode = false

		card.Notes = append(card.Notes, "Agree only if you expect "+
			pairing.Name+" to be one of your machines. Declining changes "+
			"nothing between "+pairing.IntroducedBy+" and either of them.")
	case pairing.KeyFromCode:
		card.Notes = append(card.Notes, "The pairing code carried the other "+
			"instance's identity, so its fingerprint has already been "+
			"checked against the code.")
	}

	// What else knocked while the code was up (decision AV). A PIN can be
	// read across a room, so a card with failed attempts before it is one
	// to read twice.
	switch failed := len(pairing.FailedAttempts); {
	case failed == 1:
		facts.Warning = "Another attempt at this code failed first. Check " +
			"the name and the address before agreeing."
	case failed > 1:
		facts.Warning = fmt.Sprintf("%d other attempts at this code failed "+
			"first. Check the name and the address before agreeing.", failed)
	}

	for _, attempt := range pairing.FailedAttempts {
		facts.FailedAttempts = appendFact(facts.FailedAttempts, Fact{
			Label: "Failed attempt",
			Value: attempt.Source + " — " + attempt.Outcome,
			Mono:  true,
		})
	}

	card.Pairing = facts

	// Where it is connecting from stays on the card: it is what a failed
	// attempt asks to be checked.
	card.Facts = appendFact(card.Facts,
		Fact{Label: "Connected from", Value: pairing.Address, Mono: true})

	addresses := InfoSection{Title: "Addresses"}

	for _, address := range pairing.Addresses {
		addresses.Facts = appendFact(addresses.Facts,
			Fact{Label: "Reachable at", Value: address, Mono: true})
	}

	card.Info = appendSection(card.Info, addresses)
}

// What every card has behind the (i) ---------------------------------------

func keyInfo(view bridge.RequestView) []InfoSection {
	key := view.Key
	if key == nil {
		return nil
	}

	section := InfoSection{Title: "The key"}

	section.Facts = appendFact(section.Facts,
		Fact{Label: "Label", Value: key.Label},
		Fact{Label: "Comment", Value: key.Comment},
		Fact{Label: "Algorithm", Value: key.Algorithm},
		Fact{Label: "Fingerprint", Value: key.Fingerprint, Mono: true})

	return appendSection(nil, section)
}

// originInfo is where the request came from. The program, the session and
// the walk up to it are the asking machine's account of its own processes —
// context, not proof — and a remote one's rows are marked as its word.
func originInfo(view bridge.RequestView) []InfoSection {
	who := view.Requester
	if who == nil {
		return nil
	}

	claimed := claimIf(!who.Local, claimedBy(view))

	section := InfoSection{
		Title: "Where it came from",
		Note: "The program, the session and the walk up to it are the " +
			"asking machine's account of its own processes. It is context, " +
			"not proof — a machine that lies about its own processes lies " +
			"about this too.",
	}

	section.Facts = appendFact(section.Facts,
		Fact{Label: "Machine", Value: machineOf(who)})

	if who.Headless {
		section.Facts = appendFact(section.Facts,
			Fact{Label: "Display", Value: "headless"})
	}

	section.Facts = appendFact(section.Facts,
		Fact{Label: "Address", Value: who.Address, Mono: true},
		Fact{Label: "Program", Value: who.Program, Mono: true, Claim: claimed},
		Fact{Label: "Session", Value: who.Asker, Claim: claimed},
		Fact{Label: "Started by", Value: who.Chain, Mono: true, Claim: claimed})

	return appendSection(nil, section)
}

func requestInfo(view bridge.RequestView) InfoSection {
	section := InfoSection{Title: "This request"}

	section.Facts = appendFact(section.Facts,
		Fact{Label: "Kind", Value: view.Kind},
		Fact{Label: "Asked at", Value: view.CreatedAt},
		Fact{Label: "Identifier", Value: view.ID, Mono: true})

	return section
}

func trustOf(trust *bridge.GrantTrust) *TrustNote {
	note := &TrustNote{
		Note:        trust.Note,
		Detail:      trust.Detail,
		DetailTitle: "What a timed promise trusts",
	}

	for _, fact := range trust.Facts {
		note.Facts = appendFact(note.Facts, Fact{
			Label: fact.Label,
			Value: fact.Value,
			Claim: claimIf(fact.Asserted, Asserted),
		})
	}

	return note
}

// appendFact adds the rows that have a value. A row with nothing in it is a
// label beside a blank, which says less than leaving it out.
func appendFact(list []Fact, facts ...Fact) []Fact {
	for _, fact := range facts {
		if fact.Value == "" {
			continue
		}

		list = append(list, fact)
	}

	return list
}

// appendSection adds a section that has something in it.
func appendSection(list []InfoSection, section InfoSection) []InfoSection {
	if len(section.Facts) == 0 {
		return list
	}

	return append(list, section)
}

// The change ---------------------------------------------------------------

// DiffSummary is the diffstat as one line: "3 files changed, +10 −2".
func DiffSummary(diff *bridge.DiffView) string {
	if diff == nil {
		return ""
	}

	files := fmt.Sprintf("%d files changed", diff.FilesChanged)
	if diff.FilesChanged == 1 {
		files = "1 file changed"
	}

	return fmt.Sprintf("%s, +%d −%d", files, diff.Insertions, diff.Deletions)
}

// FilePath is what one file in a diff is called, with a rename as both
// names.
func FilePath(file bridge.DiffFileView) string {
	switch {
	case file.OldPath != "" && file.NewPath != "" && file.OldPath != file.NewPath:
		return file.OldPath + " → " + file.NewPath
	case file.NewPath != "":
		return file.NewPath
	case file.OldPath != "":
		return file.OldPath
	default:
		return "(unnamed)"
	}
}

// toolCard is a tool-use or secret-resolution request (decision BC).
//
// Decision W's four facts, with the one difference these kinds make: the
// program that asked is a relay on this machine, and who the request is
// for is an agent on another machine. So "by which program on which
// machine" names the agent machine and the session, and the requester's own
// process goes behind the (i) with the rest of the origin. There is no key.
//
// The agent machine is a fact when the peer channel proved it and the
// relay's word otherwise; the session is always the agent machine's word.
// The rows are the rendered details, marked as somebody's word where the
// core says they are (architecture §9, "What the card says"): what this
// machine runs, forwards or resolves is not.
func toolCard(card *Card, view bridge.RequestView) {
	agent := view.Agent
	if agent == nil {
		agent = &bridge.AgentView{}
	}

	relay := agent.Client
	if relay == "" {
		relay = "a program on this machine"
	}

	marker := "Reported by " + relay + ". Nothing here can check it."

	if agent.Machine != "" {
		card.Lead.Machine = agent.Machine
		card.Lead.Program = "an agent"

		// A machine the peer channel proved is a fact; the session on
		// it is still the agent machine's word.
		switch {
		case !agent.MachineProven:
			card.Lead.ProgramClaim = marker
		case agent.Session != "":
			card.Lead.ProgramClaim = "The session's name is " + agent.Machine +
				"'s word. Nothing here can check it."
		}

		if agent.Session != "" {
			card.Lead.Program = "agent session " + agent.Session
		}
	}

	if view.Requester != nil && view.Requester.Local {
		card.StrictOffers = StrictOffersFor(agent.Refs, agent.StrictRefs, agent.VaultAddr)
	}

	if agent.Secrets {
		card.Verdicts = append(card.Verdicts, Verdict{
			OK:   false,
			Text: "Approving hands over the secret values themselves",
			Detail: "What the agent machine gets is the resolved environment " +
				"for its command, not the output of a command run here.",
		})
	}

	card.Notes = append(card.Notes,
		"Approving answers this request once; a standing answer is a rule, "+
			"written on this machine.")

	for _, detail := range view.Details {
		// The relay's own process is the requester, which originInfo puts
		// behind the (i); in the rows it would read as the asker.
		switch detail.Label {
		case "Program", "Asked by", "Started by":
			continue
		}

		card.Facts = appendFact(card.Facts, Fact{
			Label: detail.Label,
			Value: detail.Value,
			Mono:  detail.Label == "Arguments" || detail.Label == "Command",
			Claim: claimIf(detail.Asserted, marker),
		})
	}
}
