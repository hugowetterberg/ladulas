// Package trust is the paired-peer side of Ladulås: the records, the approval
// directions, and the pairing code that establishes them (docs/architecture.md
// §7).
//
// A trust record is the identity key of a peer plus what this instance has
// decided that peer may do. The directions are declared independently by each
// side and never negotiated: what the peer says it wrote down about us is shown
// on the pairing prompt and then forgotten. That is also why revocation is
// unilateral — nothing in a record needs the other end's agreement, so nothing
// in forgetting one does either.
package trust

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// ErrNoSuchPeer is returned when a name or fingerprint matches no record.
var ErrNoSuchPeer = errors.New("trust: no such peer")

// Store holds trust records. keystore.Vault implements it, which is what keeps
// them inside the encrypted store where §10 puts them.
//
// **A record that has been handed out is never written to again.** That is the
// whole of what makes the rest of the system safe without a lock in sight: a
// link holds the record for its peer for the lifetime of a connection, and
// every request that arrives is authorized by reading fields off a record while
// the store carries on serving. None of those readers takes a lock, and none of
// them should have to.
//
// So an implementation returns records the caller owns — a copy, or a message
// it will never touch again — and a change to a peer's permissions builds the
// replacement and swaps it in rather than reaching into the record that is out
// there being read. Applied and Renamed are how that is spelled; there is no
// in-place mutator, deliberately.
//
// The failure this rules out is not merely a torn field. `ladulas peers allow`
// sets a direction and a key list at once, and a reader part way through would
// authorize against the old direction and the new keys, or the reverse — a
// permission decision made from a state neither user ever asked for.
type Store interface {
	// Peers returns every record. The records belong to the caller.
	Peers() []*storepb.TrustRecord
	// Peer finds a record by fingerprint or by name. The record belongs to the
	// caller.
	Peer(ref string) (*storepb.TrustRecord, bool)
	// PutPeer writes a record, replacing any with the same fingerprint.
	PutPeer(record *storepb.TrustRecord) error
	// RemovePeer forgets a peer and returns the fingerprint it forgot.
	RemovePeer(ref string) (string, error)
}

// PublicKey parses the identity key out of a record.
func PublicKey(record *storepb.TrustRecord) (ssh.PublicKey, error) {
	pub, err := ssh.ParsePublicKey(record.GetIdentityPublicKey())
	if err != nil {
		return nil, fmt.Errorf("trust: unusable identity key for %q: %w",
			record.GetName(), err)
	}

	// The fingerprint is display, and the key is the record — but a record
	// whose two halves disagree has been tampered with or has been written by
	// something with a bug, and neither is a thing to authorize against.
	if got := ssh.FingerprintSHA256(pub); got != record.GetFingerprint() {
		return nil, fmt.Errorf(
			"trust: record for %q claims %s but holds %s",
			record.GetName(), record.GetFingerprint(), got)
	}

	return pub, nil
}

// NewRecord builds a trust record from what a pairing exchange established.
func NewRecord(
	name string, pub ssh.PublicKey, addresses []string,
	mayApprove, mayRequest, weInitiated bool,
) *storepb.TrustRecord {
	return &storepb.TrustRecord{
		Fingerprint:       ssh.FingerprintSHA256(pub),
		Name:              name,
		IdentityPublicKey: pub.Marshal(),
		Addresses:         addresses,
		MayApprove:        mayApprove,
		MayRequest:        mayRequest,
		PairedAt:          timestamppb.Now(),
		WeInitiated:       weInitiated,
	}
}

// Directions is everything one side has decided a peer may do. It is passed
// around whole rather than as three arguments because it is one decision: the
// caller says what the record should say afterwards, and anything it leaves out
// is a permission it is taking away.
type Directions struct {
	// MayApprove lets the peer answer this instance's requests, and MayRequest
	// lets it put requests to this instance.
	MayApprove bool
	MayRequest bool
	// AllowedKeys are the keys the peer may ask this instance to sign with, as
	// fingerprints. Resolving a label to a fingerprint happens where the keys
	// are; a record only ever holds fingerprints.
	AllowedKeys []string
	// AllKeys covers every key the instance holds, now and later (§7).
	AllKeys bool
}

// Tier is which kind of machine each side of a pairing is, as the side
// displaying the code declares it — decision BF, which reversed decision AD's
// intents.
//
// There are two kinds of machine. Trusted machines hold the keys and the
// credentials, approve, and trust each other fully: each may sign for, approve
// for and administer the others. Agent machines hold nothing and can only ask.
// So a pairing is one of three things seen from the screen the code is on:
// both trusted, the joining machine an agent machine, or this one an agent
// machine.
//
// It is the same two flags Directions holds, and the same three answers
// decision AD's Intent asked for — approver, requester, mutual — under the
// names of what the machines are rather than which way a request goes. That
// was the flexibility nobody used: a free choice of direction per pairing, and
// per-key policy on top, made a graph that was hard to hold in your head when
// what the machines actually were was two tiers. AD's own point stands
// unchanged and is why this is still one answer on one screen: the two sides
// used to declare a half each, independently, with nothing making the halves
// agree, and "this machine may approve for me" was routinely written down about
// an instance whose own user had never said it would answer anything (decision
// AC). Changing a pairing's tier means removing the peer and pairing again.
type Tier int

const (
	// TierUnspecified is not a tier. It is what an unset field reads as, and
	// it is refused rather than defaulted: guessing here is what decision AD
	// exists to stop, and BF keeps it.
	TierUnspecified Tier = iota
	// TierThisAgent: the machine displaying the code is an agent machine, and
	// the one that joins is trusted and answers for it. What somebody at a
	// headless box wants when they pair a phone. Was IntentPeerApproves.
	TierThisAgent
	// TierPeerAgent: the machine that joins is an agent machine, and this one
	// answers for it. What somebody at a desktop wants when they display a
	// code for a build box. Was IntentPeerRequests.
	TierPeerAgent
	// TierTrusted: both machines are trusted. Was IntentMutual, and adds what
	// mutual never carried: every key, and remote administration.
	TierTrusted
)

// ParseTier reads the word somebody typed or clicked.
//
// AD's words are still read, because they named the same three pairings and
// scripts have them: approver is this-agent, requester is agent, mutual is
// trusted.
func ParseTier(text string) (Tier, error) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "trusted", "mutual", "both":
		return TierTrusted, nil
	case "agent", "requester":
		return TierPeerAgent, nil
	case "this-agent", "approver":
		return TierThisAgent, nil
	default:
		return TierUnspecified, fmt.Errorf(
			"trust: %q is not a pairing tier; "+
				"use trusted, agent (the joining machine is an agent machine) "+
				"or this-agent (this machine is)", text)
	}
}

// TierOf reads a tier back out of the two flags a record holds.
func TierOf(mayApprove, mayRequest bool) Tier {
	switch {
	case mayApprove && mayRequest:
		return TierTrusted
	case mayApprove:
		return TierThisAgent
	case mayRequest:
		return TierPeerAgent
	default:
		return TierUnspecified
	}
}

// RecordTier is the tier a record is in: the one written at pairing, or for a
// record paired before tiers existed, the one its flags read as.
func RecordTier(record *storepb.TrustRecord) Tier {
	if stored := TierFromWire(record.GetTier()); stored != TierUnspecified {
		return stored
	}

	return TierOf(record.GetMayApprove(), record.GetMayRequest())
}

// Administers reports whether the peer a record describes may administer this
// instance over the peer channel (decision BF, reversing K): it is a trusted
// machine, and the record says so in its own words rather than through the
// flags. A record paired before tiers existed is never admitted, because an
// old mutual pairing was not a decision to hand that machine a shell.
func Administers(record *storepb.TrustRecord) bool {
	switch TierFromWire(record.GetTier()) {
	case TierTrusted, TierThisAgent:
		return true
	case TierPeerAgent, TierUnspecified:
	}

	return false
}

// PeerMayApprove and PeerMayRequest are the tier as the declaring side writes
// it down.
func (t Tier) PeerMayApprove() bool {
	return t == TierThisAgent || t == TierTrusted
}

// PeerMayRequest reports whether the peer may put requests to the declaring
// side.
func (t Tier) PeerMayRequest() bool {
	return t == TierPeerAgent || t == TierTrusted
}

// AllKeys reports whether the pairing lends the peer every key: only between
// trusted machines. An agent machine borrows a key when somebody lends it one
// (`ladulas peers allow --key`), as before.
func (t Tier) AllKeys() bool {
	return t == TierTrusted
}

// Mirror is the same pairing as the other side records it: an agent machine on
// one side is "this machine is an agent" on the other, and two trusted
// machines mirror to themselves.
func (t Tier) Mirror() Tier {
	switch t {
	case TierThisAgent:
		return TierPeerAgent
	case TierPeerAgent:
		return TierThisAgent
	case TierTrusted, TierUnspecified:
		return t
	}

	return TierUnspecified
}

// String is the word the command line and the API use.
func (t Tier) String() string {
	switch t {
	case TierThisAgent:
		return "this-agent"
	case TierPeerAgent:
		return "agent"
	case TierTrusted:
		return "trusted"
	case TierUnspecified:
	}

	return "none"
}

// Describe says what the tier means in the words a prompt should use.
func (t Tier) Describe() string {
	switch t {
	case TierTrusted:
		return "is a trusted machine: it may approve for this instance, " +
			"ask it to approve, use every key it holds, and administer it"
	case TierPeerAgent:
		return "is an agent machine: it may ask this instance to approve, " +
			"and holds nothing of its own"
	case TierThisAgent:
		return "is a trusted machine this agent machine asks: " +
			"it approves for this instance and may administer it"
	case TierUnspecified:
	}

	return Describe(t.PeerMayApprove(), t.PeerMayRequest())
}

// TierFromWire and TierToWire convert to the control API's enum.
//
// They live here rather than beside either caller for the reason DescribeState
// does: there is one vocabulary for a pairing's tier, and a second mapping of
// it somewhere else is a second thing to keep in step.
func TierFromWire(tier ladulasv1.PairingTier) Tier {
	switch tier {
	case ladulasv1.PairingTier_PAIRING_TIER_THIS_AGENT:
		return TierThisAgent
	case ladulasv1.PairingTier_PAIRING_TIER_PEER_AGENT:
		return TierPeerAgent
	case ladulasv1.PairingTier_PAIRING_TIER_TRUSTED:
		return TierTrusted
	case ladulasv1.PairingTier_PAIRING_TIER_UNSPECIFIED:
	}

	return TierUnspecified
}

// TierToWire is the other direction.
func TierToWire(tier Tier) ladulasv1.PairingTier {
	switch tier {
	case TierThisAgent:
		return ladulasv1.PairingTier_PAIRING_TIER_THIS_AGENT
	case TierPeerAgent:
		return ladulasv1.PairingTier_PAIRING_TIER_PEER_AGENT
	case TierTrusted:
		return ladulasv1.PairingTier_PAIRING_TIER_TRUSTED
	case TierUnspecified:
	}

	return ladulasv1.PairingTier_PAIRING_TIER_UNSPECIFIED
}

// DirectionsOf reads the decisions back out of a record.
func DirectionsOf(record *storepb.TrustRecord) Directions {
	return Directions{
		MayApprove:  record.GetMayApprove(),
		MayRequest:  record.GetMayRequest(),
		AllowedKeys: record.GetAllowedKeyFingerprints(),
		AllKeys:     record.GetMayUseAllKeys(),
	}
}

// Applied returns the record as it should read once the decisions are made.
//
// It builds a new record rather than changing the one it was given, and that is
// the rule Store states rather than a preference: the record it is given may be
// one an authorization is being decided against right now, on another goroutine
// and without a lock. A store applies this by swapping the result into the
// place the old one occupied.
func (d Directions) Applied(record *storepb.TrustRecord) *storepb.TrustRecord {
	revised := proto.CloneOf(record)

	revised.MayApprove = d.MayApprove
	revised.MayRequest = d.MayRequest
	revised.AllowedKeyFingerprints = append([]string(nil), d.AllowedKeys...)
	revised.MayUseAllKeys = d.AllKeys

	return revised
}

// Renamed returns the record under a different name, and returns a new one for
// the same reason Applied does.
func Renamed(record *storepb.TrustRecord, name string) *storepb.TrustRecord {
	revised := proto.CloneOf(record)

	revised.Name = name

	return revised
}

// Readdressed returns the record with a different set of addresses to dial the
// peer on, and returns a new one for the same reason Applied does.
//
// The list is taken as given. What to do about an address the peer no longer
// advertises but this instance is reaching it on is the caller's question,
// because only the caller knows which address that is (see peer.Node).
func Readdressed(record *storepb.TrustRecord, addresses []string) *storepb.TrustRecord {
	revised := proto.CloneOf(record)

	revised.Addresses = append([]string(nil), addresses...)

	return revised
}

// MayUseKey reports whether a peer is allowed to ask for a signature with a
// key.
//
// Holding a key for a peer is a permission of its own, separate from either
// approval direction: a peer that may ask this instance to approve is not
// thereby allowed to borrow its keys, and a peer that approves for us has no
// business signing with ours either. Nothing here falls back to a direction
// flag, so the only way to end up with key access is to have been given it.
func MayUseKey(record *storepb.TrustRecord, fingerprint string) bool {
	if record.GetMayUseAllKeys() {
		return true
	}

	for _, allowed := range record.GetAllowedKeyFingerprints() {
		if allowed == fingerprint {
			return true
		}
	}

	return false
}

// DescribeKeys renders a peer's key access the way a listing should read.
func DescribeKeys(record *storepb.TrustRecord) string {
	switch {
	case record.GetMayUseAllKeys():
		return "all"
	case len(record.GetAllowedKeyFingerprints()) == 0:
		return "none"
	default:
		return fmt.Sprintf("%d", len(record.GetAllowedKeyFingerprints()))
	}
}

// Describe renders what a pairing means, in the words a prompt should use.
//
// The two directions are separate sentences on purpose: "this machine may
// approve for me" and "this machine may ask me to approve" are different
// decisions with different blast radii, and a prompt that collapsed them into
// "trust this peer" would be hiding the one that matters.
func Describe(mayApprove, mayRequest bool) string {
	switch {
	case mayApprove && mayRequest:
		return "may approve signing requests for this instance, " +
			"and may ask this instance to approve its own"
	case mayApprove:
		return "may approve signing requests for this instance"
	case mayRequest:
		return "may ask this instance to approve its signing requests"
	default:
		return "may do nothing until a direction is granted"
	}
}

// DescribeShort says the same thing as Describe in the words a list row has
// space for.
//
// It is here rather than in whatever is drawing the row because both wordings
// are describing the same pair of permissions and they have to agree: a row
// that says one thing and the card behind it another is worse than a row that
// says nothing. The two directions stay distinguishable, which is the part of
// Describe's reasoning that survives being shortened.
func DescribeShort(mayApprove, mayRequest bool) string {
	switch {
	case mayApprove && mayRequest:
		return "Approves and asks"
	case mayApprove:
		return "Approves for this instance"
	case mayRequest:
		return "Asks this instance to approve"
	default:
		return "No direction yet"
	}
}

// DescribeState says how a peer is reachable right now, in the words every
// surface shows: the pill on a card, the STATE column of `ladulas peers list`,
// and the badge on the phone.
//
// It lives here for the reason DescribeShort does — two surfaces describing the
// same fact have to agree — and it existed twice before that, once in
// internal/command and once in internal/frontend, which is exactly the drift
// this package is for.
//
// **Not being connected is not the same as not being available**, and the
// difference is which side does the dialling. A machine that listens is
// something this instance dials, so a link that is not up is a machine that is
// not there: "connecting" while it tries, "offline" once a dial has failed. A
// phone listens to nothing. It reaches *us* — when somebody opens the app, when
// a push wakes it, when it polls — so a phone with no link is the ordinary state
// of a phone in a pocket, and calling that "offline" says its keys are gone when
// they are one notification away (§11, decision T). What it gets instead is when
// it was last here, which is the question somebody actually has: a phone seen a
// minute ago and a phone seen in March want different things done.
//
// Whether the peer can be dialled is what tells the two apart, because it is
// the same thing the dialling is decided on (Dialable). Until there was a path
// that is not an address this read "a peer whose record carries no address is
// one nothing can dial", and that is still how a phone looks; what changed is
// that the address list is no longer the only way to be dialable, so it is not
// what this function is given.
//
// The path is given too, and the ordinary one, direct, is not named: a peer
// connected the way every peer has always been connected reads "connected", as
// it did. A path that is not that is worth a word on the pill, because which
// path a peer is on is the first thing anybody asks once there is more than
// one.
func DescribeState(state PeerState, now time.Time) string {
	words := DescribeStateWords(state)
	if words == LastSeenWords {
		return DescribeLastSeen(state.LastSeen, now)
	}

	return words
}

// LastSeenWords is what DescribeStateWords says of a peer it describes by when
// it was last here. The age that follows them is the surface's to add, against
// its own clock (DescribeLastSeen).
const LastSeenWords = "last seen"

// DescribeLastSeen is "last seen 4m ago": LastSeenWords and how long before
// now the peer was last here.
func DescribeLastSeen(at, now time.Time) string {
	return LastSeenWords + " " + DescribeAge(now.Sub(at))
}

// DescribeStateWords is DescribeState without the clock: the same words, with
// the age left off a peer described by when it was last here, which then reads
// LastSeenWords alone.
//
// A view that is kept and drawn again later carries these rather than
// DescribeState's sentence (decision CE). "last seen 4m ago" is true for a
// minute; kept, it is wrong the minute after, and worked out again it is a
// change every minute with nothing having happened — which is what made the
// window's old poll deliver a reading every minute. The instant goes beside
// the words, and the surface says the age when it draws.
func DescribeStateWords(state PeerState) string {
	if state.Online {
		if state.Path == "" || state.Path == PathDirect {
			return "connected"
		}

		return "connected, " + state.Path
	}

	// A peer that only asks this instance for approvals is never dialled from
	// here, so like a phone it is described by when it was last here: it
	// comes to us, to ask or to sync. This used to answer "listening"
	// whatever the record said, which put a machine that called a minute ago
	// and one that had not called since March under the same word.
	// "listening" is left for when nothing is known, because last-seen is
	// forgotten on every restart (peer.Node.seen) and what is true then is
	// what this instance is doing, not anything about the peer.
	if !state.MayApprove {
		if !known(state.LastSeen) {
			return "listening"
		}

		return LastSeenWords
	}

	if !state.Dialable {
		if !known(state.LastSeen) {
			// Not "never": this instance forgets when a peer was last here every
			// time it restarts (peer.Node.seen), so the honest statement is about
			// what it is doing rather than about the peer's history.
			return "waiting to hear from it"
		}

		return LastSeenWords
	}

	if state.LastError != "" {
		return "offline"
	}

	return "connecting"
}

// PeerState is what DescribeState needs to know about a peer. It is a struct
// rather than the positional list it used to be because the list had grown to
// six facts of three types, two of them booleans next to each other, and a
// caller that swapped Online and Dialable would compile.
type PeerState struct {
	// Online is a link, a dial or an inbound call that is up right now.
	Online bool
	// Dialable is Dialable, StatusDialable or PendingDialable: whether this
	// instance can reach out to the peer at all.
	Dialable bool
	// Path is the path word for the contact when Online is true (PathDirect),
	// and may be empty.
	Path string
	// MayApprove is the record's direction: whether the peer approves for this
	// instance, which is the only direction anything here dials for.
	MayApprove bool
	// LastError is why the last dial failed, when it did.
	LastError string
	// LastSeen is the last contact, in either direction.
	LastSeen time.Time
}

// DescribeStatus is DescribeState over the control API's peer, which is what
// every surface has in hand: the window, `ladulas peers list` and the phone's
// rows all describe a PeerStatus, and they used to each carry the same
// six-line adapter.
func DescribeStatus(status *ladulasv1.PeerStatus, now time.Time) string {
	return DescribeState(StateOf(status), now)
}

// DescribeStatusWords is DescribeStateWords over the control API's peer.
func DescribeStatusWords(status *ladulasv1.PeerStatus) string {
	return DescribeStateWords(StateOf(status))
}

// StateOf reads a PeerState out of the control API's peer.
func StateOf(status *ladulasv1.PeerStatus) PeerState {
	state := PeerState{
		Online:     status.GetOnline(),
		Dialable:   StatusDialable(status),
		Path:       status.GetPath(),
		MayApprove: status.GetMayApprove(),
		LastError:  status.GetLastError(),
	}

	// Not AsTime on its own: a nil timestamp becomes the epoch there, and known
	// catches that, but the zero time says "no contact" without relying on it.
	if status.GetLastSeenAt() != nil {
		state.LastSeen = status.GetLastSeenAt().AsTime()
	}

	return state
}

// known reports whether a timestamp is a time rather than an absence.
//
// Both spellings of "no time" have to be caught. A Go zero `time.Time` is the
// year 1, and a nil protobuf timestamp becomes `time.Unix(0, 0)` — the epoch,
// which is emphatically not `IsZero()`. Missing that turned a phone nothing had
// heard from into one "last seen 20683 days ago", which is 1970 counted in days
// and the sort of thing a reader has to decode rather than read.
func known(at time.Time) bool {
	return !at.IsZero() && at.Unix() > 0
}

// DescribeAge is how long ago something was, in the two or three characters a
// pill has room for. It rounds down and stops at days, because "last seen 4d
// ago" and "last seen 4d 7h ago" lead to the same decision.
func DescribeAge(since time.Duration) string {
	switch {
	case since < time.Minute:
		return "just now"
	case since < time.Hour:
		return fmt.Sprintf("%dm ago", int(since.Minutes()))
	case since < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(since.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(since.Hours()/24))
	}
}

// MatchesRef reports whether a record answers to a name or fingerprint.
func MatchesRef(record *storepb.TrustRecord, ref string) bool {
	return record.GetFingerprint() == ref ||
		strings.EqualFold(record.GetName(), ref)
}
