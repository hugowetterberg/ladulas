package desktop

import (
	"fmt"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The Keys screen and the sheets behind it (§10, §12, decisions S, T, AF, AG
// and AU), in the viewer's words, so that the two windows say the same while
// both exist. What a row is called, which pills it carries, what each switch
// says it would do and what pressing it twice says are decided here; the
// toolkit lays them out.

// The Keys screen's sections.
const (
	KeysTitle = "Keys"

	OffersHeading = "Handed to this instance"
	OffersNote    = "A paired machine has copied a key here. It is not in the " +
		"store, signs nothing and is offered to no agent until somebody at " +
		"this end accepts it."

	StoreHeading = "In this instance's store"
	NoKeysTitle  = "No keys"
	NoKeysNote   = "The + above makes one in the daemon's store. This window " +
		"shows keys and never holds one."

	ParkedHeading = "Added through the agent"
	ParkedNote    = "Programs have put these in the agent with ssh-add or its " +
		"equivalent. They are held in memory, never in the store, and are " +
		"never lent to a paired machine; a restart or a seal drops them."

	PromisesHeading     = "Promises about these keys"
	NothingStanding     = "Nothing standing"
	NothingStandingNote = "Everything promised about these keys has been taken " +
		"back or has run out."

	BorrowedHeading = "Lent by paired machines"
	NothingLent     = "Nothing lent"
	NothingLentNote = "A paired machine that holds keys and lets this one use " +
		"them lists them here, reachable or not."

	// HomeOffersHeading is the same offers on Home, where they are a thing
	// waiting for somebody rather than a fact about the store.
	HomeOffersHeading = "Keys handed to this instance"
)

// KeyPills are the words on a key's row that say why it might not be in use,
// and where else it is. "off" wins over "not offered": a disabled key is not
// offered either, and saying both would be saying the weaker thing twice.
func KeyPills(key bridge.KeyView) []string {
	var pills []string

	switch {
	case key.Disabled:
		pills = append(pills, "off")
	case !key.AgentUse:
		pills = append(pills, "not offered")
	}

	switch {
	case key.Hardware:
		pills = append(pills, "secure element")
	case len(key.HandedTo) > 0 || key.ReceivedFrom != nil:
		pills = append(pills, "copied")
	}

	return pills
}

// WhereElse is the other machines that hold a key, for the head of its
// sheet: the list somebody needs after losing one of them, because those are
// the ends the key has to be rotated at. A key that exists only here has
// none.
func WhereElse(key bridge.KeyView) []Fact {
	var facts []Fact

	if from := key.ReceivedFrom; from != nil {
		facts = append(facts, Fact{Label: "Received from", Value: transferWords(*from)})
	}

	for _, copied := range key.HandedTo {
		facts = append(facts, Fact{Label: "Handed to", Value: transferWords(copied)})
	}

	if key.Hardware {
		facts = append(facts, Fact{
			Label: "Private half",
			Value: "In this machine's secure element. It cannot be copied out, " +
				"so it cannot be handed to another machine.",
		})
	}

	return facts
}

func transferWords(t bridge.KeyTransferView) string {
	if t.At == "" {
		return t.Peer
	}

	return t.Peer + ", " + t.At
}

// BorrowedState is a borrowed key's pill. A copy in this instance's own
// store is what signs, so the row is about where else the key lives rather
// than about reaching for it.
func BorrowedState(key bridge.BorrowedKeyView) string {
	switch {
	case key.HeldHere:
		return "held here too"
	case key.Available:
		return "available"
	default:
		return "unreachable"
	}
}

// LastOffered is the line under a borrowed key that cannot be reached now,
// empty when there is nothing to say.
func LastOffered(key bridge.BorrowedKeyView) string {
	if key.Available || key.LastSeen == "" {
		return ""
	}

	return "Last offered " + key.LastSeen
}

// Toggle is a switch on a sheet: what it is now, what that means, and what
// pressing it would do. It is one press, because pressing again undoes it.
type Toggle struct {
	Title string
	Note  string
	// More is a second paragraph under the note, empty for none.
	More   string
	Button string
	// Warning is said in red above the button, when there is something
	// to be read before pressing it.
	Warning string
}

// AgentUseOf is whether the agent offers a key (decision T).
func AgentUseOf(offered bool) Toggle {
	if offered {
		return Toggle{
			Title:  "Offered to the agent",
			Button: "Stop offering it",
			Note: "ssh tries it, in the order the agent lists keys. A key that " +
				"is only ever used from one host, or only for signing commits, " +
				"can be taken out of the list so logins elsewhere stop offering it.",
		}
	}

	return Toggle{
		Title:  "Not offered to the agent",
		Button: "Offer it to the agent",
		Note: "ssh does not try it. It still signs when asked for by name, and a " +
			"paired machine that borrows it still can.",
	}
}

// EnabledOf is whether a key signs at all: the stronger switch, kept apart
// from the agent's the way `ladulas keys disable` is from `keys agent --off`.
func EnabledOf(disabled bool) Toggle {
	if disabled {
		return Toggle{
			Title:  "Off",
			Button: "Turn it back on",
			Note: "The key signs for nobody: not the agent here, not a commit " +
				"that names it, not a paired machine that borrowed it. It is " +
				"still in the store and turns back on from here.",
		}
	}

	return Toggle{
		Title:  "On",
		Button: "Turn it off",
		Note: "The key signs when asked. Turning it off keeps it in the store " +
			"and stops every use of it at once — the switch to reach for when " +
			"something about a machine that can use it is in doubt, and " +
			"removing would be one step too many.",
	}
}

// The key sheet's sections.
const (
	PublicKeyHeading = "Public key"
	PublicKeyNote    = "The half that goes into GitHub, an authorized_keys file " +
		"or an allowed_signers file. It is nobody's secret; the private half " +
		"never leaves the daemon's store."

	AgentHeading   = "The agent"
	EnabledHeading = "On or off"

	SendHeading = "Hand to a paired machine"
	SendNote    = "The private half is copied to that machine, where somebody has " +
		"to accept it before it is a key there. Afterwards it exists on both " +
		"and nothing can take it back. A key in a secure element cannot be " +
		"sent at all, and the daemon says so."
	SendNoPeers = "No machine is paired with this one. Pairing is under Add a " +
		"machine on the home screen; a key can be handed to a machine once it is."
	SendMachineLabel    = "Machine"
	SendPassphraseLabel = "Store passphrase to confirm"
	SendNeedsPassphrase = "The store passphrase is needed to confirm this."
	SendIdle            = "Hand the key over"
	SentNote            = "It is waiting to be accepted there. A machine that " +
		"could not be reached keeps it queued and gets it when it is next around."

	RemoveHeading = "Remove"
	RemoveNote    = "Removing takes the key out of the daemon's store. Every " +
		"agent stops offering it and every paired machine that borrowed it " +
		"loses it; the public half stays wherever it was put and names nothing."
)

// SendKeyPress is handing a key over, asked twice (§12, decision S).
func SendKeyPress(key, peer string) PressTwice {
	return PressTwice{
		Idle:  SendIdle,
		Armed: "Send " + key + " to " + peer + " — this cannot be undone",
		Note: "Press again to send it. The key will exist on both machines, and " +
			"the only way back is to rotate it everywhere it is known, exactly " +
			"as if it had leaked.",
	}
}

// Sent is the button once the key is on its way.
func Sent(peer string) string {
	return "Sent to " + peer
}

// PeerChoice is a machine in the list a key may be handed to.
func PeerChoice(peer bridge.PeerView) string {
	if peer.Dialable {
		return peer.Name
	}

	return peer.Name + " — not reachable now"
}

// RemoveKeyPress is removing a key, asked twice (§12).
func RemoveKeyPress(key string) PressTwice {
	return PressTwice{
		Idle:  "Remove this key",
		Armed: "Forget " + key + " — this cannot be undone",
		Note: "Press again to remove it. Nothing here keeps a copy; a key that " +
			"is still wanted somewhere has to be handed to that machine first.",
	}
}

// SendKey hands a portable key to a paired machine (decision S), and wipes
// the passphrase once the daemon has answered, whatever it answered: the
// bytes are this package's copy, frontend.API wipes the body it encoded from
// them, and the bridge wipes its own.
func SendKey(
	api *frontend.API, key, peer string, passphrase Passphrase,
) (bridge.SentKeyView, error) {
	defer passphrase.Wipe()

	sent, err := api.SendKey(bridge.SendKeyBody{
		Key:        key,
		Peer:       peer,
		Passphrase: passphrase,
	})
	if err != nil {
		return bridge.SentKeyView{}, fmt.Errorf("hand the key over: %w", err)
	}

	return sent, nil
}

// Making a key, behind the + in the Keys screen's title bar (decision AF).
const (
	NewKeyTitle              = "Make a new key"
	NewKeyAction             = "Add key"
	NewKeyLabel              = "Name"
	NewKeyLabelPlaceholder   = "work"
	NewKeyComment            = "Comment"
	NewKeyCommentPlaceholder = "hugo@guppy"
	NewKeyButton             = "Generate a key"
	NewKeyNote               = "An ed25519 key, generated by the daemon and kept " +
		"in its encrypted store. Nothing offers it to an agent or lends it to a " +
		"paired machine until you say so."
)

// OfferTitle is an offered key's row title.
func OfferTitle(offer bridge.KeyOfferView) string {
	if offer.Label == "" {
		return "A key"
	}

	return offer.Label
}

// OfferFrom is the line under it.
func OfferFrom(offer bridge.KeyOfferView) string {
	return "From " + offer.Peer
}

// Answering an offer (decision S).
const (
	OfferCompareNote = "Compare that fingerprint with the machine that sent it. " +
		"Nothing else about this key was checked: the transfer proves which " +
		"paired machine it came from and not which key was meant."
	OfferAccepting  = "Accepting"
	OfferNameLabel  = "Name here"
	OfferAccept     = "Accept the key"
	OfferRefuse     = "Refuse and forget it"
	offerAcceptNote = "Accepting copies the private half into this instance's " +
		"store, where it signs like any other key. The key then exists on both " +
		"machines and nothing can take it back — a key sent to the wrong " +
		"machine has to be rotated, exactly like one that leaked. Refusing " +
		"keeps nothing here; %s is not told and still holds it."
)

// OfferSheetTitle is the sheet's title.
func OfferSheetTitle(offer bridge.KeyOfferView) string {
	return "A key from " + offer.Peer
}

// OfferFacts are who sent it and when.
func OfferFacts(offer bridge.KeyOfferView) []Fact {
	return []Fact{
		{Label: "Sent by", Value: offer.Peer},
		{Label: "Its fingerprint", Value: offer.PeerFingerprint, Mono: true},
		{Label: "Arrived", Value: offer.Received},
	}
}

// OfferAcceptNote is what each answer costs, said before either is pressed.
func OfferAcceptNote(offer bridge.KeyOfferView) string {
	return fmt.Sprintf(offerAcceptNote, offer.Peer)
}

// OfferAnswer is the body of an answer. Refusing names no label; accepting
// names the one typed, and an empty one keeps the sender's.
func OfferAnswer(accept bool, label string) bridge.KeyOfferAnswerBody {
	if !accept {
		return bridge.KeyOfferAnswerBody{}
	}

	return bridge.KeyOfferAnswerBody{Accept: true, Label: label}
}

// ParkedTitle is a parked key's row title (decision AU).
func ParkedTitle(key bridge.LocalKeyView) string {
	if key.Label == "" {
		return "(no label)"
	}

	return key.Label
}

// ParkedSheetTitle is the (i)'s title.
func ParkedSheetTitle(key bridge.LocalKeyView) string {
	if key.Label == "" {
		return "A parked key"
	}

	return key.Label
}

// ParkedBy is the line under it: who put it there.
func ParkedBy(key bridge.LocalKeyView) string {
	if key.AddedBy == "" {
		return "Added by a program"
	}

	return "Added by " + key.AddedBy
}

// ParkedPills are its constraints.
func ParkedPills(key bridge.LocalKeyView) []string {
	var pills []string

	if key.Certificate {
		pills = append(pills, "certificate")
	}

	if key.Confirm {
		pills = append(pills, "confirm each use")
	}

	return pills
}

// ParkedExpiry says when it goes, as of now: "Goes in 4h 31m." The view
// carries the instant (decision CE), and the Keys page says this again as the
// clock moves rather than waiting for the key to change.
func ParkedExpiry(key bridge.LocalKeyView, now time.Time) string {
	if key.Expires == "" {
		return "Stays until the daemon restarts or the store is sealed."
	}

	at, err := time.Parse(time.RFC3339, key.ExpiresAt)
	if err != nil {
		return "Goes " + key.Expires + "."
	}

	return "Goes in " + RoughDuration(at.Sub(now)) + "."
}

// RoughDuration is a length of time as a card says it: "11h 48m", "3d 2h",
// "40m", "moments" for anything shorter than a minute.
func RoughDuration(d time.Duration) string {
	const day = 24 * time.Hour

	d = d.Round(time.Minute)

	switch {
	case d >= day:
		return fmt.Sprintf("%dd %dh", d/day, (d%day)/time.Hour)
	case d >= time.Hour:
		return fmt.Sprintf("%dh %dm", d/time.Hour, (d%time.Hour)/time.Minute)
	case d >= time.Minute:
		return fmt.Sprintf("%dm", d/time.Minute)
	default:
		return "moments"
	}
}

// ParkedForget is the one-press Forget: forgetting drops a cached credential
// the program will park again, and a second press on a trivial action teaches
// people to press twice without reading.
const ParkedForget = "Forget"

// ParkedSheetNote is under the (i)'s facts.
const ParkedSheetNote = "A parked key is a credential Ladulås is holding, not a " +
	"key it manages: nothing here watched it being made, and it cannot be sent " +
	"to a paired machine. `ladulas keys promote` keeps one in the store."

// ParkedFacts is the (i): the fingerprints, the program, the clock and the
// constraints, for whoever wants to check the row against `ssh-add -l`.
func ParkedFacts(key bridge.LocalKeyView) []Fact {
	facts := []Fact{{Label: "Fingerprint", Value: key.Fingerprint, Mono: true}}

	if key.Certificate && key.KeyFingerprint != "" {
		facts = append(facts, Fact{
			Label: "Key under the certificate", Value: key.KeyFingerprint, Mono: true,
		})
	}

	if key.Algorithm != "" {
		facts = append(facts, Fact{Label: "Algorithm", Value: key.Algorithm})
	}

	addedBy := key.AddedBy
	if addedBy == "" {
		addedBy = "a program"
	}

	facts = append(facts, Fact{Label: "Added by", Value: addedBy})

	if key.Added != "" {
		facts = append(facts, Fact{Label: "Added", Value: key.Added})
	}

	expires := key.Expires
	if expires == "" {
		expires = "with the next restart or seal"
	}

	each := "signs for the session that parked it, asks for any other"
	if key.Confirm {
		each = "asks, as the program requested"
	}

	return append(facts,
		Fact{Label: "Expires", Value: expires},
		Fact{Label: "Each use", Value: each})
}

// EndorsementRow is one promise another holder of a key has made about a
// machine, as its card says it (decision AG).
type EndorsementRow struct {
	Title string
	Sub   string
	Pill  string
	// Count is how much has been done under it, empty for nothing.
	Count string
	Key   string
	// Notes are said under it: why it is not applied here, that it was
	// first seen as it was first used, what has not been reported.
	Notes []string
}

// EndorsementOf words one.
func EndorsementOf(item bridge.EndorsementSummaryView) EndorsementRow {
	row := EndorsementRow{
		Title: item.Description,
		Sub:   item.Expires + " · from " + item.Issuer + " · for " + item.Requester,
		Pill:  "not applied here",
		Key:   item.Key,
	}

	if row.Title == "" {
		row.Title = "A promise about a key"
	}

	if item.UseCount > 0 {
		row.Count = strconv.Itoa(item.UseCount)
	}

	switch {
	case !item.Live:
		row.Notes = append(row.Notes, Capitalise(item.InertBecause)+".")
	case !item.Published:
		// A promise that arrived on the request that spent it was never
		// visible before it was spent, which is the state publishing
		// exists to avoid and cannot always reach.
		row.Notes = append(row.Notes, "This arrived with a request rather than "+
			"being published ahead of one, so it was first seen as it was first used.")
	}

	if item.Live {
		row.Pill = "signing"
	}

	if item.Unreported > 0 {
		row.Notes = append(row.Notes, strconv.Itoa(item.Unreported)+
			" of those have not been reported to "+item.Issuer+" yet.")
	}

	return row
}

// Taking a promise back (decision AG).
const (
	// RetractBusy is the button while the holders are being told.
	RetractBusy = "Telling the holders…"
	// RetractReason is what the record says about why.
	RetractReason = "taken back at the desktop"
)

// RetractPress is taking one back, asked twice: what it cannot do is reach
// the holders it could not reach, so a retraction is a thing that
// half-happens and then has to be understood.
func RetractPress() PressTwice {
	return PressTwice{
		Idle:  "Take it back",
		Armed: "Take it back from every holder that answers",
	}
}

// RetractBody is the call's body.
func RetractBody(item bridge.EndorsementSummaryView) bridge.RetractEndorsementBody {
	return bridge.RetractEndorsementBody{ID: item.ID, Key: item.Key, Reason: RetractReason}
}

// Retracted is the "Taken back" sheet: what actually happened, which is not
// always what was asked for.
type Retracted struct {
	Title     string
	Note      string
	Told      []string
	Unreached []string
	// Warning is said under the unreached, and Nobody when there was
	// nobody to tell.
	Warning string
	Nobody  string
}

// RetractedOf words the answer.
func RetractedOf(item bridge.EndorsementSummaryView, result bridge.RetractedView) Retracted {
	r := Retracted{
		Title: "Taken back",
		Note: "It is gone from this machine, and " + item.Requester +
			" cannot spend it here again whatever it presents.",
		Told:      result.Told,
		Unreached: result.Unreached,
	}

	if len(r.Unreached) > 0 {
		r.Warning = "Those are still honouring it. The retraction reaches them " +
			"when they are next in touch — with this machine or with any other " +
			"holder that has it — and the promise runs out on its own whether " +
			"or not anybody gets through."
	}

	if len(r.Told) == 0 && len(r.Unreached) == 0 {
		r.Nobody = "No other holder of that key is known here, so there was " +
			"nobody to tell."
	}

	return r
}

// RetractionRow is a promise that has been taken back, kept on screen until
// what it took back would have expired anyway.
type RetractionRow struct {
	Title string
	Sub   string
	Key   string
	Note  string
}

// RetractionOf words one.
func RetractionOf(item bridge.RetractionSummaryView) RetractionRow {
	sub := "by " + item.Issuer
	if item.Reason != "" {
		sub += " — " + item.Reason
	}

	return RetractionRow{
		Title: "Taken back: " + item.Target,
		Sub:   sub,
		Key:   item.Key,
		Note: "Remembered until " + item.Until + ", so that a copy presented " +
			"after this is refused rather than honoured.",
	}
}

// Capitalise upper-cases the first letter, for a clause the daemon wrote that
// is said as a sentence.
func Capitalise(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	if size == 0 {
		return text
	}

	return string(unicode.ToUpper(first)) + text[size:]
}
