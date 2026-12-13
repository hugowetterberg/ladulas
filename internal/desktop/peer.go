package desktop

import (
	"net/url"
	"slices"
	"strings"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// A paired machine's page and the cog behind it (§7, §12, decisions T and
// AF), in the viewer's words.

// NotPaired is the page for a fingerprint the instance does not list.
const (
	NotPairedTitle = "Not paired"
	NotPairedNote  = "This instance is not paired with that machine, or the " +
		"pairing has been revoked since this window last looked."
)

// FindPeer is the paired machine with a fingerprint.
func FindPeer(in bridge.InstanceView, fingerprint string) (bridge.PeerView, bool) {
	for _, peer := range in.Peers {
		if peer.Fingerprint == fingerprint {
			return peer, true
		}
	}

	return bridge.PeerView{}, false
}

// PeerReach is the card under a peer that cannot be dialled: what "not
// connected" means depends on which side does the dialling, and a pill has
// no room to say so (§11, decision T).
type PeerReach struct {
	Connected bool
	Title     string
	Sub       string
}

// ReachOf is that card, and false for a peer this instance dials.
func ReachOf(peer bridge.PeerView) (PeerReach, bool) {
	if peer.Dialable {
		return PeerReach{}, false
	}

	r := PeerReach{
		Connected: peer.State == "connected",
		Sub: peer.Name + " has no address to dial. It reaches this machine — " +
			"when somebody opens it, when a push wakes it — so not being " +
			"connected is not the same as not being available.",
	}

	switch {
	case r.Connected:
		r.Title = "Connected to this machine now"
	case peer.LastSeen != "":
		r.Title = "Last connected " + peer.LastSeen
	default:
		// Not "never": what this machine knows about a device that comes
		// to it is forgotten when the daemon restarts, so the claim it
		// can make is about itself.
		r.Title = "Has not been in touch since this machine started"
	}

	return r, true
}

// LentBy is the keys a peer lends this instance.
func LentBy(in bridge.InstanceView, peer bridge.PeerView) []bridge.BorrowedKeyView {
	var lent []bridge.BorrowedKeyView

	for _, key := range in.Borrowed {
		if key.Peer == peer.Name {
			lent = append(lent, key)
		}
	}

	return lent
}

// LentHeading heads them.
const LentHeading = "Keys it lends this instance"

// PairingSheetTitle is the cog's sheet.
func PairingSheetTitle(peer bridge.PeerView) string {
	return "Paired with " + peer.Name
}

// PeerFactsNote is under the facts.
const PeerFactsNote = "The fingerprint is what the two machines compared when " +
	"they paired."

// PeerFacts are what the pairing is: the fingerprint compared, the addresses,
// when it was last connected (for a peer this side dials — for one that
// dials in, the page has said it in a sentence), and the path and the tunnel
// while it is in contact (decisions AX and AY).
func PeerFacts(peer bridge.PeerView) []Fact {
	facts := []Fact{{Label: "Fingerprint", Value: peer.Fingerprint, Mono: true}}

	for i, address := range peer.Addresses {
		label := ""
		if i == 0 {
			label = "Addresses"
		}

		facts = append(facts, Fact{Label: label, Value: address, Mono: true})
	}

	if peer.Dialable {
		facts = append(facts, Fact{Label: "Last connected", Value: peer.LastSeen})
	}

	if peer.Path != "" {
		facts = append(facts, Fact{Label: "Path", Value: peer.Path})
	}

	if peer.Tunnel != "" {
		facts = append(facts, Fact{Label: "Tunnel", Value: peer.Tunnel})
	}

	// Whose word the pairing rests on, when it came from an introduction
	// rather than a code (decision BV).
	if peer.IntroducedBy != "" {
		facts = append(facts, Fact{Label: "Introduced by", Value: peer.IntroducedBy})
	}

	return facts
}

// IntroducedHere is the machines a peer introduced to this one (decision BV),
// which revoking it offers to revoke as well.
func IntroducedHere(in bridge.InstanceView, peer bridge.PeerView) []bridge.PeerView {
	var out []bridge.PeerView

	for _, other := range in.Peers {
		if other.IntroducedByFingerprint == peer.Fingerprint {
			out = append(out, other)
		}
	}

	return out
}

// CascadeChoice is the checkbox under revoking a machine that introduced
// others here.
func CascadeChoice(names []string) string {
	return "Also revoke what it introduced: " + strings.Join(names, ", ")
}

// Renaming a peer: this side's own label, which travels nowhere (§7).
const (
	NameHeading = "Name"
	RenameNote  = "This side's label for the machine. It travels nowhere; the " +
		"machine goes on calling itself whatever it likes."
	RenameLabel  = "Known here as"
	RenameButton = "Rename"
)

// RenameCheck is a typed name, trimmed, and why it is not sent when it is
// not: the refusal is a sentence for beside the field, not an error.
func RenameCheck(current, typed string) (wanted, refusal string) {
	wanted = strings.TrimSpace(typed)

	switch wanted {
	case "":
		return "", "A machine needs a name."
	case current:
		return "", "That is what it is called already."
	}

	return wanted, ""
}

// Renamed is what a rename that took says.
func Renamed(name string) string {
	return "It is " + name + " here now."
}

// The three answers to which keys a peer may sign with (decision T).
const (
	AccessNone = "none"
	AccessAll  = "all"
	AccessSome = "some"
)

// Choice is one answer in a list of them: the value sent and the words shown.
type Choice struct {
	Value string
	Label string
}

// AccessChoices are the three, in the viewer's words. "Every key" is a
// decision worth making in those words rather than one arrived at by ticking
// everything that happens to exist today.
var AccessChoices = []Choice{
	{Value: AccessNone, Label: "None of this machine's keys"},
	{Value: AccessAll, Label: "Every key this machine holds, including ones made later"},
	{Value: AccessSome, Label: "Only the keys ticked below"},
}

// Key access on the sheet.
const (
	AccessHeading = "Keys it may use"
	AccessNote    = "Pairing grants directions, never keys; this is the " +
		"separate decision. The choice is the whole of what it may use " +
		"afterwards, so a key left unticked is withdrawn, and the machine's " +
		"agent stops offering it within a heartbeat."
	AccessLabel  = "It may sign with"
	AccessNoKeys = "This machine holds no keys to lend."
	AccessApply  = "Apply"
)

// KeyAccessWords is how many of this machine's keys a peer may use, in the
// listing's words.
func KeyAccessWords(peer bridge.PeerView) string {
	switch {
	case peer.KeyAccess != "":
		return peer.KeyAccess
	case peer.MayUseKeys:
		return "all"
	default:
		return "none"
	}
}

// AccessTitle heads the card.
func AccessTitle(peer bridge.PeerView) string {
	return "May use " + KeyAccessWords(peer) + " of this machine's keys"
}

// KeyTick is a key on the ticked list.
type KeyTick struct {
	Fingerprint string
	Label       string
	Ticked      bool
}

// PeerKeys is the key-access form: a choice of three, then the list when the
// choice is "some". It is applied whole, the way `ladulas peers allow --key`
// reads its flags. Use it on one goroutine.
type PeerKeys struct {
	Peer   string
	Choice string
	Ticks  []KeyTick
}

// NewPeerKeys starts the form from what the peer may use now.
func NewPeerKeys(peer bridge.PeerView, held []bridge.KeyView) *PeerKeys {
	form := PeerKeys{Peer: peer.Fingerprint, Choice: AccessNone}

	switch {
	case peer.MayUseKeys:
		form.Choice = AccessAll
	case len(peer.AllowedKeys) > 0:
		form.Choice = AccessSome
	}

	for _, key := range held {
		label := key.Label
		if key.Comment != "" {
			label += " — " + key.Comment
		}

		form.Ticks = append(form.Ticks, KeyTick{
			Fingerprint: key.Fingerprint,
			Label:       label,
			Ticked:      slices.Contains(peer.AllowedKeys, key.Fingerprint),
		})
	}

	return &form
}

// Choose picks one of the three.
func (f *PeerKeys) Choose(choice string) {
	f.Choice = choice
}

// Tick ticks a key or unticks it.
func (f *PeerKeys) Tick(fingerprint string, on bool) {
	for i := range f.Ticks {
		if f.Ticks[i].Fingerprint == fingerprint {
			f.Ticks[i].Ticked = on
		}
	}
}

// ShowList says the ticked list is drawn.
func (f *PeerKeys) ShowList() bool {
	return f.Choice == AccessSome
}

// Body is what Apply sends: every key and nothing listed, or the ticked keys,
// or nothing at all.
func (f *PeerKeys) Body() bridge.PeerKeysBody {
	all := f.Choice == AccessAll
	keys := []string{}

	if f.Choice == AccessSome {
		for _, tick := range f.Ticks {
			if tick.Ticked {
				keys = append(keys, tick.Fingerprint)
			}
		}
	}

	return bridge.PeerKeysBody{Peer: f.Peer, AllKeys: &all, Keys: keys}
}

// Ending a pairing (§12): the one thing on any of these screens that cannot
// be undone by doing it again.
const (
	EndHeading = "End the pairing"
	EndNote    = "Revoking takes back everything this pairing granted: the " +
		"direction, any keys it lends, any promise made under it, and the " +
		"connection it is holding, and tells your other machines to forget " +
		"it too. What this side lets it do is changed without revoking, above."
)

// EndPairingPress is ending one, asked twice.
func EndPairingPress(name string) PressTwice {
	return PressTwice{
		Idle:  "Revoke this pairing",
		Armed: "Forget " + name + " — this cannot be undone",
		Note: "Press again to forget it. This side alone decides; " + name +
			" is not asked and finds out by being dropped.",
	}
}

// The buttons on a pairing under way (§7): the card to answer, when this
// side still has to, and calling it off.
const (
	CallOff = "Call off"
	Answer  = "Answer"
)

// PairingRequestID is the request a pairing under way is answered on, from
// the viewer link the bridge hands over, and empty when this side has
// answered already.
func PairingRequestID(item bridge.PairingSummaryView) string {
	_, query, ok := strings.Cut(item.URL, "?")
	if !ok {
		return ""
	}

	values, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}

	return values.Get("request")
}
