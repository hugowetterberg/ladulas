package bridge

import (
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/transport"
	"github.com/hugowetterberg/ladulas/pkg/trust"
	"golang.org/x/crypto/ssh"
)

// The view types are the bridge contract. They are hand-written rather than
// protojson of the wire types because they are a different thing: the wire
// schema is what peers agree on, and this is what a viewer needs in order to
// draw a card. Keeping them apart means a field can be added to either without
// the other having to change, and it keeps the raw signed object — which the
// viewer has no use for — off the wire to the webview.

// RequestView is one approval request, ready to render.
type RequestView struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	CreatedAt string `json:"createdAt,omitempty"`
	Title     string `json:"title"`
	Subject   string `json:"subject,omitempty"`
	// Danger marks warnings that should be shown in red rather than amber.
	Danger   bool         `json:"danger,omitempty"`
	Warnings []string     `json:"warnings,omitempty"`
	Details  []DetailView `json:"details,omitempty"`
	Grant    *GrantOffer  `json:"grant,omitempty"`
	// GrantOnly says the only approval on offer is a timed one: the request
	// asked for a promise ahead of the login it is about and carries no payload,
	// so a plain yes would grant nothing and settle the card (decision AO). A
	// surface that sets this draws the lengths and no Approve button; one that
	// ignores it draws a button the daemon refuses.
	GrantOnly bool `json:"grantOnly,omitempty"`

	Key       *KeyView       `json:"key,omitempty"`
	Requester *RequesterView `json:"requester,omitempty"`

	Git     *GitView     `json:"git,omitempty"`
	SSHAuth *SSHAuthView `json:"sshAuth,omitempty"`
	Sshsig  *SshsigView  `json:"sshsig,omitempty"`
	Opaque  *OpaqueView  `json:"opaque,omitempty"`
	Pairing *PairingView `json:"pairing,omitempty"`

	// Agent is who a tool-use or secret-resolution request is for (decision
	// BC). The rest of such a request is drawn from Details: a surface with no
	// card of its own for the kind draws those, every row asserted, and a
	// phone that has never heard of the kind does exactly that.
	Agent *AgentView `json:"agent,omitempty"`
}

// AgentView is the agent machine and session a tool-use or secret-resolution
// request is for, and the program on this machine that relayed it. All of it
// is that program's word.
//
// Its keys were snake_case until decision BS, when the phones first read it;
// they are the bridge's camelCase now, like every other view.
type AgentView struct {
	Machine string `json:"machine,omitempty"`
	// MachineProven says the trusted machine named Machine from the peer
	// channel's proof, rather than on a local program's word.
	MachineProven bool   `json:"machineProven,omitempty"`
	Session       string `json:"session,omitempty"`
	Client        string `json:"client,omitempty"`
	// Secrets says an approval hands over secret values rather than running
	// something.
	Secrets bool `json:"secrets,omitempty"`
	// Refs are the secret references an approval hands over: a
	// resolution's, or a run's or a session opening's configured ones.
	// StrictRefs are those the requesting daemon says are strict, and
	// VaultAddr the Vault address the vault:// ones resolve against
	// (decision BP).
	Refs       []string `json:"refs,omitempty"`
	StrictRefs []string `json:"strictRefs,omitempty"`
	VaultAddr  string   `json:"vaultAddr,omitempty"`
	// StrictOffers are the marks a card may offer to set from them: each
	// reference not strict yet and the folder it is in (decision BP, step 5).
	// Only the requesting instance keeps the marks, so a card for one of its
	// own requests marks them there and then, and a card for a peer's asks
	// the peer with POST /api/v1/requests/{id}/strict, naming the labels
	// (decision BS). Either way marking answers nothing.
	StrictOffers []StrictOfferView `json:"strictOffers,omitempty"`
}

// StrictOfferView is one mark a card may offer, as the approver names it to
// the requester. The address and the target are left out on purpose: the
// requester works its offers out again from its own copy of the request, and
// an approver's word on either would be a way to mark something else.
type StrictOfferView struct {
	// Label is "local://prod/db" or "vault://secret/prod/" — what the button
	// says and what POST /api/v1/requests/{id}/strict takes.
	Label string `json:"label"`
	// Folder says the mark covers everything below it.
	Folder bool `json:"folder,omitempty"`
}

// DetailView is a labelled line for the kinds that have no card of their own.
type DetailView struct {
	Label    string `json:"label"`
	Value    string `json:"value"`
	Asserted bool   `json:"asserted,omitempty"`
}

// GrantOffer is what "approve for a while" may be on this request: how far the
// promise can reach, how long it may run, and the lengths worth one tap
// (decision V).
//
// It replaced a list of four ready-made buttons, and the reason is what those
// buttons could not say. A length was a label — "approve this kitty window for
// 3 hours" — so the promise's reach was written into the same word as its
// length, four times over, and the wider promise was not on offer at all. Here
// the two are asked separately: who it is made to, and then how long, on a
// clock.
// GrantPlaceView is one machine a promise could be kept on (decision BY).
type GrantPlaceView struct {
	// ID is what an answer names; empty is this device.
	ID   string `json:"id"`
	Name string `json:"name"`
	Here bool   `json:"here,omitempty"`
}

// DefaultPlace is the place a surface starts on: this device when it is one
// of them, since it signs without another hop, and otherwise the first.
func DefaultPlace(places []GrantPlaceView) int {
	for i, place := range places {
		if place.Here {
			return i
		}
	}

	return 0
}

type GrantOffer struct {
	// Session is who a session-wide promise would be made to, worded for a
	// button: "this kitty window" (decision U). Empty when the request named no
	// session, and then there is only the machine to promise anything to.
	Session string `json:"session,omitempty"`
	// Machine is the machine that asked, for the wider promise.
	Machine string `json:"machine"`
	// MaxSeconds is as long as this instance will promise anything for. A
	// surface offers nothing past it and the bridge refuses anything past it.
	MaxSeconds int64 `json:"maxSeconds"`
	// Suggestions are the lengths a policy considers worth one tap. Nothing
	// says a promise has to be one of them.
	Suggestions []int64 `json:"suggestions,omitempty"`
	// Places are where the promise could be kept, when the request reached
	// this device by more than one road (decision BY): the machines that
	// passed it on, and this one when it holds the key. Empty when there is
	// nothing to choose; an answer naming none takes the default.
	Places []GrantPlaceView `json:"places,omitempty"`
	// Trust is set when the promise would rest on something the requesting
	// machine only asserted (decision X), and says what it is before it is made.
	Trust *GrantTrust `json:"trust,omitempty"`
}

// GrantTrust is the note a grant offer carries when the promise would lean on
// requester-asserted context (decision X): the facts it would take on the
// requester's word, a line saying so, and the fuller explanation a surface puts
// behind a disclosure. It is set only for a request from another machine — when
// the requester is this machine the asserted context is this machine's own word
// — and only when a grant's scope would pin something unverified, so an ordinary
// local commit does not carry it.
type GrantTrust struct {
	// Facts are the asserted scope fields the promise would pin, labelled the
	// way every asserted line on the card is.
	Facts []DetailView `json:"facts,omitempty"`
	// Note is the one line shown beside the length.
	Note string `json:"note"`
	// Detail is the fuller explanation of what the promise trusts the remote to
	// keep telling the truth about, meant for a disclosure.
	Detail string `json:"detail"`
}

// KeyView is a key: the one a request wants to use, or one the instance holds.
//
// Everything after Comment is only filled for a key the instance holds. Public
// is the authorized_keys line, which is what the public half is for — it goes
// into GitHub, an authorized_keys file, an allowed_signers file — and a screen
// that showed a key without a way to get that line out was a screen somebody
// had to leave for a terminal. AgentUse is whether the agent offers the key
// (decision T); a key a request names has already been offered, so the
// question does not arise there. Disabled is the stronger switch: a disabled
// key signs for nobody until it is turned back on. Hardware says the private
// half is in a secure element, which is what decides that the key cannot be
// handed to another machine (decision S). HandedTo and ReceivedFrom are the
// other machines that hold a copy — the list somebody needs after losing one
// of them, because those are the ends the key has to be rotated at.
type KeyView struct {
	Label       string `json:"label"`
	Fingerprint string `json:"fingerprint"`
	Algorithm   string `json:"algorithm,omitempty"`
	// Caution is a label for the key's algorithm, "Not quantum-safe", and
	// CautionDetail the sentence behind it (keystore.AlgorithmCaution);
	// both empty for an algorithm with nothing to warn of.
	Caution       string            `json:"caution,omitempty"`
	CautionDetail string            `json:"cautionDetail,omitempty"`
	Comment       string            `json:"comment,omitempty"`
	Public        string            `json:"public,omitempty"`
	AgentUse      bool              `json:"agentUse,omitempty"`
	Disabled      bool              `json:"disabled,omitempty"`
	Hardware      bool              `json:"hardware,omitempty"`
	HandedTo      []KeyTransferView `json:"handedTo,omitempty"`
	ReceivedFrom  *KeyTransferView  `json:"receivedFrom,omitempty"`
}

// KeyTransferView is one machine a key was copied to or from, and when.
type KeyTransferView struct {
	// Peer is the machine's name, or its fingerprint when the name is gone
	// with the pairing.
	Peer        string `json:"peer"`
	Fingerprint string `json:"fingerprint,omitempty"`
	// At is when, rendered for the screen the way an offer's arrival is;
	// empty when the store did not record it.
	At string `json:"at,omitempty"`
}

func keyTransferView(transfer *ladulasv1.KeyTransferInfo) KeyTransferView {
	view := KeyTransferView{
		Peer:        transfer.GetPeerName(),
		Fingerprint: transfer.GetPeerFingerprint(),
	}

	if view.Peer == "" {
		view.Peer = view.Fingerprint
	}

	if at := transfer.GetAt(); at != nil {
		view.At = at.AsTime().Local().Format(time.RFC1123)
	}

	return view
}

// caution is what a key's algorithm warns of (keystore.AlgorithmCaution), for
// the views to carry beside the algorithm itself.
func caution(algorithm string) (string, string) {
	c := keystore.AlgorithmCaution(algorithm)

	return c.Label, c.Detail
}

// storedKeyView is a key the instance holds, with the public half rendered.
//
// The line is rendered here rather than by the host because every host hands
// over the same wire-format bytes and none of them should have to know what
// an authorized_keys line looks like. A public half that does not parse is
// left out rather than reported: the key still signs, and the fingerprint
// beside it is the store's, not this function's.
func storedKeyView(key *ladulasv1.KeyInfo) KeyView {
	view := KeyView{
		Label:       key.GetLabel(),
		Fingerprint: key.GetFingerprint(),
		Algorithm:   key.GetAlgorithm(),
		Comment:     key.GetComment(),
		// Unset means offered, as it does in the store (decision T).
		AgentUse: key.AgentUse == nil || key.GetAgentUse(),
		Disabled: key.GetDisabled(),
		Hardware: key.GetHardware(),
	}

	view.Caution, view.CautionDetail = caution(view.Algorithm)

	for _, transfer := range key.GetHandedTo() {
		view.HandedTo = append(view.HandedTo, keyTransferView(transfer))
	}

	if from := key.GetReceivedFrom(); from != nil {
		received := keyTransferView(from)
		view.ReceivedFrom = &received
	}

	if pub, err := ssh.ParsePublicKey(key.GetPublicKey()); err == nil {
		line := strings.TrimRight(string(ssh.MarshalAuthorizedKey(pub)), "\r\n")

		// The comment is what an authorized_keys line says the key is, and
		// the label is the next best name when nobody gave it one — the same
		// choice `ladulas keys public` makes.
		comment := key.GetComment()
		if comment == "" {
			comment = key.GetLabel()
		}

		if comment != "" {
			line += " " + comment
		}

		view.Public = line
	}

	return view
}

// RequesterView says who is asking.
type RequesterView struct {
	Name     string `json:"name,omitempty"`
	Local    bool   `json:"local"`
	Headless bool   `json:"headless,omitempty"`
	Program  string `json:"program,omitempty"`
	Address  string `json:"address,omitempty"`
	// App is the name of what asked — `kitty`, `emacs` — and Asker is the same
	// name with the session that says so (decision U). Both are the thing a
	// card leads with: the helper at the socket is `ssh` whoever ran it, and
	// the session is what tells one window from another. Chain is the walk from
	// the helper up to it, so the name can be checked rather than believed, and
	// belongs with the rest of the detail behind an (i).
	App   string `json:"app,omitempty"`
	Asker string `json:"asker,omitempty"`
	Chain string `json:"chain,omitempty"`
}

// IdentityView is a git author, committer or tagger.
type IdentityView struct {
	Name     string `json:"name,omitempty"`
	Email    string `json:"email,omitempty"`
	Time     string `json:"time,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// HeaderView is an object header the schema has no field for.
type HeaderView struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// GitView is the rich commit card.
//
// Verified is the field the whole card hangs off: it says whether the object
// below was checked against the bytes being signed, and the viewer renders a
// different provenance line depending on it (§5).
type GitView struct {
	Verified          bool   `json:"verified"`
	VerificationError string `json:"verificationError,omitempty"`
	ObjectType        string `json:"objectType,omitempty"`
	Operation         string `json:"operation,omitempty"`

	// Requester-asserted.
	Repository string `json:"repository,omitempty"`
	OriginURL  string `json:"originUrl,omitempty"`
	Branch     string `json:"branch,omitempty"`
	// Project is the synced project the repository is in, as one line
	// (approval.SyncedProjectLine), and ProjectCaution the sentence that
	// goes with it wherever it is shown (decision BK). Both empty for a
	// repository sync does not know.
	Project        string `json:"project,omitempty"`
	ProjectCaution string `json:"projectCaution,omitempty"`

	// Derived from the signed bytes.
	Subject string `json:"subject,omitempty"`
	Message string `json:"message,omitempty"`
	// Body is the message with its subject line taken off, for a surface that
	// has already shown the subject somewhere else — which on a phone is the
	// summary card at the top of the screen (decision W). Sending both is not a
	// convenience: splitting the message where the first newline is would be a
	// renderer working out what "the subject" means, and the whole of §5 is
	// that what is shown beside a signature is parsed once, on this side.
	Body         string        `json:"body,omitempty"`
	Author       *IdentityView `json:"author,omitempty"`
	Committer    *IdentityView `json:"committer,omitempty"`
	Tagger       *IdentityView `json:"tagger,omitempty"`
	Tag          string        `json:"tag,omitempty"`
	TaggedObject string        `json:"taggedObject,omitempty"`
	TaggedType   string        `json:"taggedType,omitempty"`
	Tree         string        `json:"tree,omitempty"`
	Parents      []string      `json:"parents,omitempty"`
	ExtraHeaders []HeaderView  `json:"extraHeaders,omitempty"`

	Diff *DiffView `json:"diff,omitempty"`
}

// StrictMarkedView is what the requester marked from a card's offers, by
// label, in the order they were asked for (decision BS).
type StrictMarkedView struct {
	Marked []string `json:"marked"`
}

// DiffView is the change, already parsed.
type DiffView struct {
	FilesChanged   int32          `json:"filesChanged"`
	Insertions     int32          `json:"insertions"`
	Deletions      int32          `json:"deletions"`
	Range          string         `json:"range,omitempty"`
	Truncated      bool           `json:"truncated,omitempty"`
	TruncationNote string         `json:"truncationNote,omitempty"`
	Error          string         `json:"error,omitempty"`
	Files          []DiffFileView `json:"files,omitempty"`
}

// DiffFileView is one file's diff.
type DiffFileView struct {
	OldPath    string         `json:"oldPath,omitempty"`
	NewPath    string         `json:"newPath,omitempty"`
	Status     string         `json:"status,omitempty"`
	Insertions int32          `json:"insertions"`
	Deletions  int32          `json:"deletions"`
	Binary     bool           `json:"binary,omitempty"`
	ModeChange string         `json:"modeChange,omitempty"`
	Truncated  bool           `json:"truncated,omitempty"`
	Hunks      []DiffHunkView `json:"hunks,omitempty"`
}

// DiffHunkView is one @@ section.
type DiffHunkView struct {
	Header string         `json:"header"`
	Lines  []DiffLineView `json:"lines,omitempty"`
}

// DiffLineView is one line, with its +/- already resolved to a kind so the
// viewer never has to look at the first character of anything.
type DiffLineView struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// SSHAuthView is the login card.
type SSHAuthView struct {
	Destination string `json:"destination,omitempty"`
	HostKey     string `json:"hostKey,omitempty"`
	// KnownHosts is the verdict as a sentence and Known is the same verdict as
	// a fact. Both are here because a card that leads with "a known host" and
	// hides the fingerprint behind an (i) needs the verdict without reading the
	// sentence back: a surface that decided by matching on the words would be
	// working out here what was already worked out in Go.
	KnownHosts string   `json:"knownHosts,omitempty"`
	Known      bool     `json:"known,omitempty"`
	Username   string   `json:"username,omitempty"`
	Forwarded  bool     `json:"forwarded,omitempty"`
	Bound      bool     `json:"bound"`
	Path       []string `json:"path,omitempty"`
}

// SshsigView is a signature that is not a commit, and a commit signature that
// arrived through the plain agent with nothing but a digest.
type SshsigView struct {
	Namespace     string `json:"namespace,omitempty"`
	HashAlgorithm string `json:"hashAlgorithm,omitempty"`
	Digest        string `json:"digest,omitempty"`
}

// OpaqueView is a payload that classified as nothing.
type OpaqueView struct {
	Reason string `json:"reason,omitempty"`
	Length uint32 `json:"length,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// PairingView is a trust change.
//
// Both fingerprints are here because both have to be on screen. The integrity
// of a trust-on-first-use pairing is that the two machines show the same pair
// of fingerprints and their users agree they match; a card showing only the
// other side's would leave nothing to compare it against (§7).
type PairingView struct {
	Name        string `json:"name,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Address     string `json:"address,omitempty"`
	MayApprove  bool   `json:"mayApprove,omitempty"`
	MayRequest  bool   `json:"mayRequest,omitempty"`
	// Direction is those two flags as the sentence every surface words them
	// with (trust.Describe), because what a pairing is for is one decision
	// somebody made on one screen and not two checkboxes to read off
	// (decision AD). It is rendered here for the reason PeerView's is: a card
	// that worded it itself would be a second wording to keep in step.
	Direction        string `json:"direction,omitempty"`
	LocalName        string `json:"localName,omitempty"`
	LocalFingerprint string `json:"localFingerprint,omitempty"`
	InitiatedLocally bool   `json:"initiatedLocally,omitempty"`
	// KeyFromCode says the peer's identity arrived in the pairing code itself,
	// which makes the visual channel the integrity root and leaves the user
	// nothing to compare by hand.
	KeyFromCode bool     `json:"keyFromCode,omitempty"`
	Addresses   []string `json:"addresses,omitempty"`
	// IntroducedBy names the trusted machine whose word this pairing rests on,
	// when it came from an introduction rather than a code (decision BV). The
	// key is the one that machine has for the peer, and there is no code.
	IntroducedBy            string `json:"introducedBy,omitempty"`
	IntroducedByFingerprint string `json:"introducedByFingerprint,omitempty"`
	// FailedAttempts are the attempts at the code that failed before this one,
	// on the side that displayed it (decision AV). A card with any is a card
	// to read twice: a PIN can be seen across a room.
	FailedAttempts []PairingAttemptView `json:"failedAttempts,omitempty"`
}

// PeerView is a paired instance in the status pane.
//
// Direction and Summary are the same fact at two lengths: the sentence a card
// has room for, and the few words a list row does. Both are rendered in Go
// (trust.Describe and trust.DescribeShort) so that a surface which shows one
// and a surface which shows the other cannot drift apart.
type PeerView struct {
	Name        string   `json:"name"`
	Fingerprint string   `json:"fingerprint"`
	Direction   string   `json:"direction"`
	Summary     string   `json:"summary,omitempty"`
	State       string   `json:"state"`
	Addresses   []string `json:"addresses,omitempty"`
	// MayUseKeys says this peer may ask for signatures with every key this
	// instance holds (decision T). It is a permission somebody has to be able to
	// give from the device holding the key, which on a phone is this field and a
	// switch beside it.
	MayUseKeys bool `json:"mayUseKeys"`
	// AllowedKeys are the keys the peer may use when it is not every key, as
	// fingerprints, which is how the trust record holds them and how a form
	// matches them against the keys the instance lists.
	AllowedKeys []string `json:"allowedKeys,omitempty"`
	// KeyAccess is the same thing in the words a listing uses: all, none, or how
	// many.
	KeyAccess string `json:"keyAccess,omitempty"`
	// Dialable says this instance can reach out to the peer, which is true of a
	// machine that listens and false of a phone. It is the difference between a
	// peer that is missing when there is no link and one that is simply not
	// holding one open (trust.DescribeState), and a surface needs it to know
	// which sentence to put beside the state.
	Dialable bool `json:"dialable"`
	// Path is which kind of path the peer is in contact over while it is, in
	// the control API's word for it ("direct", "tunnel direct", "tunnel
	// relayed <region>"; decision AY), and empty while it is not. It
	// is carried separately from State so that a surface which wants to show
	// the path beside the pill does not have to parse the pill; State already
	// names any path that is not the ordinary one (trust.DescribeState).
	Path string `json:"path,omitempty"`
	// Tunnel is what this instance knows about a tunnel to the peer, in the
	// daemon's word from the one set decisions AX and AY define
	// (trust.DescribeTunnel): "tunnel off here", "tunnel relayed fra",
	// "fallback to direct, because …", and so on.
	// Empty from a daemon too old to say.
	Tunnel string `json:"tunnel,omitempty"`
	// IntroducedBy names the trusted machine whose introduction this pairing
	// came from, when it did (decision BV).
	IntroducedBy            string `json:"introducedBy,omitempty"`
	IntroducedByFingerprint string `json:"introducedByFingerprint,omitempty"`
	// LastSeen is when there was last a link, for the rows that have not got one
	// now. It is the absolute time rather than "4m ago" because a screen that
	// wants a countdown has State for that, and a screen that wants to know
	// whether a phone has been near this machine today wants the clock.
	// LastSeenAt is the same instant as RFC 3339, for StateAt.
	LastSeen   string `json:"lastSeen,omitempty"`
	LastSeenAt string `json:"lastSeenAt,omitempty"`
}

// StateAt is the peer's state as of now. A State of trust.LastSeenWords is a
// peer described by when it was last here, and the age is said here, against
// the drawer's clock, rather than carried: a view that carried "last seen 4m
// ago" would be wrong a minute later, or be a change every minute with nothing
// having happened (decision CE).
func (p PeerView) StateAt(now time.Time) string {
	if p.State != trust.LastSeenWords {
		return p.State
	}

	at, err := time.Parse(time.RFC3339, p.LastSeenAt)
	if err != nil {
		return p.State
	}

	return trust.DescribeLastSeen(at, now)
}

// InvitationView is a pairing code as a screen shows it (§7, decisions AD and
// AV).
//
// The ways in are all here because they are one invitation seen by different
// kinds of machine: another desktop or a headless box types the PIN with the
// address beside it, a window somewhere else pastes the full code, a phone
// points a camera at the QR, and for the overlap release an older version
// types the ten-character code. Which is easiest depends on what the person is
// holding rather than on anything this instance knows.
type InvitationView struct {
	// PIN is the six digits, in the two groups they are displayed in. It is
	// what a joining desktop or box types.
	PIN string `json:"pin,omitempty"`
	// Code is the ten characters an older version types, labelled as such
	// wherever it is shown.
	Code string `json:"code,omitempty"`
	// FullCode is the string behind the QR, and the one to paste into another
	// window. It carries the identity key, so a side that has it pins before
	// it connects and has nothing left to compare by hand.
	FullCode  string   `json:"fullCode,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
	// ExpiresAt is when the code stops working, for a countdown. The pairing it
	// opens has no clock on it at all (decision M) — this is the other half.
	ExpiresAt string `json:"expiresAt,omitempty"`
	// Intent is the word, for a surface that shows which of the three was
	// chosen, and Direction is the sentence it means.
	Intent    string `json:"intent"`
	Direction string `json:"direction"`
	// Join is the command line to run on the other machine, ready to be copied
	// — the address that is most likely to work and the PIN.
	Join string `json:"join,omitempty"`
	// OlderJoin is the same for an older version, with the ten-character code.
	OlderJoin string `json:"olderJoin,omitempty"`
	// Attempts are the failed attempts so far, newest last.
	Attempts []PairingAttemptView `json:"attempts,omitempty"`
	// Ended is why the code was withdrawn early, when it was: its attempts
	// were spent, and the screen offers a new PIN.
	Ended string `json:"ended,omitempty"`
	// Announcement says whether a joining machine will find this one in its
	// list, and if not why not (decision AW).
	Announcement string `json:"announcement,omitempty"`
	// OffNetwork says whether the full code pairs from another network,
	// through the pairing server, and if not why not (decision AZ).
	OffNetwork string `json:"offNetwork,omitempty"`
}

// PairingAttemptView is a failed attempt at a displayed code.
type PairingAttemptView struct {
	Source  string `json:"source"`
	At      string `json:"at,omitempty"`
	Outcome string `json:"outcome"`
}

func invitationView(invitation Invitation) InvitationView {
	view := InvitationView{
		PIN:          trust.PIN(invitation.PIN).Display(),
		Code:         invitation.Code,
		FullCode:     invitation.FullCode,
		Addresses:    invitation.Addresses,
		Intent:       invitation.Intent.String(),
		Direction:    invitation.Intent.Describe(),
		Ended:        invitation.Ended,
		Announcement: invitation.Announcement,
		OffNetwork:   invitation.OffNetwork,
	}

	for _, attempt := range invitation.Attempts {
		entry := PairingAttemptView{Source: attempt.Source, Outcome: attempt.Outcome}

		if !attempt.At.IsZero() {
			entry.At = attempt.At.Format(time.RFC3339)
		}

		view.Attempts = append(view.Attempts, entry)
	}

	if !invitation.Expires.IsZero() {
		view.ExpiresAt = invitation.Expires.Format(time.RFC3339)
	}

	// The first address is the one the instance itself puts first, which is the
	// one it thinks is most likely to be reachable. A person with a machine
	// this does not suit has the whole list beside it.
	address := "<host:port>"
	if len(invitation.Addresses) > 0 {
		address = invitation.Addresses[0]
	}

	if invitation.PIN != "" {
		view.Join = fmt.Sprintf("ladulas pair --address %s --pin %s",
			address, invitation.PIN)
	}

	if invitation.Code != "" {
		view.OlderJoin = fmt.Sprintf("ladulas pair %s --code %s",
			address, invitation.Code)
	}

	return view
}

// PairingSummaryView is a pairing under way, in the status pane.
//
// It is beside the waiting requests rather than inside them because it is a
// different question. A card asks "do these two fingerprints match"; this list
// says which pairings exist at all, including the ones this side has already
// answered and which are only waiting for somebody at the other machine. Those
// have no card and never will, and without a row here there would be no way to
// see one, let alone call it off (§7).
type PairingSummaryView struct {
	Session          string `json:"session"`
	Name             string `json:"name"`
	Fingerprint      string `json:"fingerprint"`
	LocalFingerprint string `json:"localFingerprint,omitempty"`
	Direction        string `json:"direction,omitempty"`
	State            string `json:"state"`
	// URL is the card to answer it on, when this side has still to answer.
	URL string `json:"url,omitempty"`
}

// BorrowedKeyView is a key that lives on a paired instance (§10, decision N).
//
// It is a section of its own rather than a flag on KeyView because the two
// answer different questions. The keys list says what this machine holds; this
// says what it can reach for, where each of those lives, and — the field the
// whole thing exists for — whether reaching for it would get anywhere right
// now. A phone is unreachable most of the time by construction, so "not
// available" is an ordinary state and is shown as one rather than by leaving
// the row out.
type BorrowedKeyView struct {
	Label       string `json:"label"`
	Fingerprint string `json:"fingerprint"`
	Algorithm   string `json:"algorithm,omitempty"`
	// Caution is a label for the key's algorithm, "Not quantum-safe", and
	// CautionDetail the sentence behind it (keystore.AlgorithmCaution);
	// both empty for an algorithm with nothing to warn of.
	Caution       string `json:"caution,omitempty"`
	CautionDetail string `json:"cautionDetail,omitempty"`
	Comment       string `json:"comment,omitempty"`
	// Peer is the name this instance gave the machine that holds the key.
	Peer string `json:"peer"`
	// Available is whether the holder is there and still offering it.
	Available bool `json:"available"`
	// LastSeen is when the holder last said so, for the rows that are not.
	LastSeen string `json:"lastSeen,omitempty"`
	// HeldHere says the same key is in this instance's own store, which is what
	// the row means when it means "this also lives on that machine" rather than
	// "this can be reached for": the copy here signs, awake or not (§10).
	HeldHere bool `json:"heldHere,omitempty"`
}

// KeyOfferView is a portable key a paired machine has handed this instance and
// nobody here has answered yet (decision S).
//
// It is not a KeyView with a flag on it: an offer is not a key this instance
// holds, and the whole point of the design is that it does not become one until
// somebody says so. What the surface needs is the fingerprint to compare, who
// sent it, and when it arrived — the private half never reaches a viewer, which
// is the same rule KeyView follows for the keys that were accepted.
type KeyOfferView struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Comment   string `json:"comment,omitempty"`
	Algorithm string `json:"algorithm,omitempty"`
	// Caution is a label for the key's algorithm, "Not quantum-safe", and
	// CautionDetail the sentence behind it (keystore.AlgorithmCaution);
	// both empty for an algorithm with nothing to warn of.
	Caution       string `json:"caution,omitempty"`
	CautionDetail string `json:"cautionDetail,omitempty"`
	Fingerprint   string `json:"fingerprint"`
	// Peer is the name this instance gave the machine that sent it, and
	// PeerFingerprint what the two compared when they paired.
	Peer            string `json:"peer"`
	PeerFingerprint string `json:"peerFingerprint,omitempty"`
	// Received says when it arrived twice, for the same reason a grant says
	// when it runs out twice: the sentence is what a card wants, and the
	// timestamp is what a shell counting the minutes needs.
	Received   string `json:"received,omitempty"`
	ReceivedAt string `json:"receivedAt,omitempty"`
}

// keyOfferView renders one offer for a viewer.
func keyOfferView(offer *ladulasv1.KeyOfferInfo) KeyOfferView {
	view := KeyOfferView{
		ID:              offer.GetId(),
		Label:           offer.GetLabel(),
		Comment:         offer.GetComment(),
		Algorithm:       offer.GetAlgorithm(),
		Fingerprint:     offer.GetFingerprint(),
		Peer:            offer.GetPeerName(),
		PeerFingerprint: offer.GetPeerFingerprint(),
	}

	view.Caution, view.CautionDetail = caution(view.Algorithm)

	if at := offer.GetReceivedAt(); at != nil {
		local := at.AsTime().Local()

		view.Received = local.Format(time.RFC1123)
		view.ReceivedAt = local.Format(time.RFC3339)
	}

	return view
}

// LocalKeyView is a key a program parked in the agent (§10, decision AU), as
// the Keys screen lists it: what it is called, who put it there, and when it
// goes. Not a KeyView, deliberately — a parked key has no public line to copy
// out, no agent switch, nowhere else it lives and no way to be sent, and a
// row drawn from KeyView would offer every one of those.
type LocalKeyView struct {
	// Label is the comment the key was parked under; empty when none was.
	Label string `json:"label,omitempty"`
	// Fingerprint is of what the agent lists — the certificate's, when the
	// key was parked with one — and KeyFingerprint is the key's own.
	Fingerprint    string `json:"fingerprint"`
	KeyFingerprint string `json:"keyFingerprint,omitempty"`
	Algorithm      string `json:"algorithm,omitempty"`
	// Caution is a label for the key's algorithm, "Not quantum-safe", and
	// CautionDetail the sentence behind it (keystore.AlgorithmCaution);
	// both empty for an algorithm with nothing to warn of.
	Caution       string `json:"caution,omitempty"`
	CautionDetail string `json:"cautionDetail,omitempty"`
	Certificate   bool   `json:"certificate,omitempty"`
	// AddedBy is the walk from the program to its session, the way a prompt
	// names an asker (decision U): "tsh ← zsh ← kitty".
	AddedBy string `json:"addedBy,omitempty"`
	// Added and Expires are the times on the clock, for a card; AddedAt and
	// ExpiresAt the stamps behind them. Expires is empty for a key that lives
	// until the daemon restarts.
	//
	// Until decision CE's absolute times Expires was "in 4h 31m", worked out
	// when the view was made. A view that is kept goes stale with that in it,
	// and one worked out again changes every minute with nothing having
	// happened; how long is left is the drawer's to say, from ExpiresAt.
	Added     string `json:"added,omitempty"`
	AddedAt   string `json:"addedAt,omitempty"`
	Expires   string `json:"expires,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	// Confirm says the program asked for every use to be confirmed.
	Confirm bool `json:"confirm,omitempty"`
}

func localKeyView(key *ladulasv1.LocalKeyInfo) LocalKeyView {
	view := LocalKeyView{
		Label:          key.GetLabel(),
		Fingerprint:    key.GetFingerprint(),
		KeyFingerprint: key.GetKeyFingerprint(),
		Algorithm:      key.GetAlgorithm(),
		Certificate:    key.GetCertificate(),
		Confirm:        key.GetConfirm(),
	}

	view.Caution, view.CautionDetail = caution(view.Algorithm)

	if proc := key.GetAddedBy(); proc != nil {
		exe := filepath.Base(proc.GetExecutable())
		if proc.GetExecutable() == "" {
			exe = fmt.Sprintf("pid %d", proc.GetPid())
		}

		view.AddedBy = exe

		if chain := approval.AskerChain(proc); chain != "" {
			view.AddedBy = exe + " ← " + chain
		}
	}

	if at := key.GetAddedAt(); at != nil {
		local := at.AsTime().Local()

		view.Added = local.Format(time.RFC1123)
		view.AddedAt = local.Format(time.RFC3339)
	}

	if at := key.GetExpiresAt(); at != nil {
		local := at.AsTime().Local()

		view.Expires = local.Format(time.RFC1123)
		view.ExpiresAt = local.Format(time.RFC3339)
	}

	return view
}

// InstanceView is the status pane.
type InstanceView struct {
	Name        string            `json:"name"`
	Fingerprint string            `json:"fingerprint"`
	Locations   []LocationView    `json:"locations,omitempty"`
	Keys        []KeyView         `json:"keys,omitempty"`
	Borrowed    []BorrowedKeyView `json:"borrowed,omitempty"`
	// Offers are the portable keys paired machines have handed this instance
	// and nobody has answered (decision S). Waiting for somebody rather than
	// held, which is why they are not in Keys.
	Offers []KeyOfferView `json:"offers,omitempty"`
	// LocalKeys are the keys programs have parked in the agent (decision AU):
	// held in memory rather than in the store, which is why they are not in
	// Keys either.
	LocalKeys []LocalKeyView     `json:"localKeys,omitempty"`
	Grants    []GrantSummaryView `json:"grants,omitempty"`
	// EndedGrants are the promises that ran out or were taken back in the
	// last day, newest first (decision CD): shown dimmed after the live ones,
	// so that the list does not go blank the moment a grant ends.
	EndedGrants []GrantSummaryView `json:"endedGrants,omitempty"`
	// Delegations are the promises somebody else made about this instance,
	// which it keeps for itself (decision P). The other side of Grants, and a
	// separate list because they are answered from here and revoked elsewhere.
	Delegations []DelegationSummaryView `json:"delegations,omitempty"`
	Peers       []PeerView              `json:"peers,omitempty"`
	Recent      []ActivityView          `json:"recent,omitempty"`
	Pending     []PendingView           `json:"pending,omitempty"`
	Pairings    []PairingSummaryView    `json:"pairings,omitempty"`
	// Endorsements are the promises other holders of a key have made about a
	// machine, and Retractions the ones that have been taken back (decision
	// AG). Both are listed in full, including the promises this instance only
	// carries and will never act on: what a surface must be able to answer is
	// "what is this machine signing under", and a filtered list cannot.
	Endorsements []EndorsementSummaryView `json:"endorsements,omitempty"`
	Retractions  []RetractionSummaryView  `json:"retractions,omitempty"`
	// Lock is the store's state, when the host manages one (§10).
	Lock *LockView `json:"lock,omitempty"`
	// Away is on while no front end is attached at the instance, or its desk
	// is soft-locked: tool rules that allow are not answering, and every tool
	// request goes to a person (decision BC).
	Away bool `json:"away,omitempty"`
	// Settings is the part of the policy a surface may show and change, when
	// the host offers one (§9).
	Settings *SettingsView `json:"settings,omitempty"`
	// Listen is where the peer channel listens, when the host can say (§8,
	// decision AH). UnlockAtLogin is the other per-instance setting a surface
	// may change (decision I); each is present only on a host that offers it,
	// so a screen draws the sections it has and no heading over a control that
	// would answer 501.
	Listen        *ListenView        `json:"listen,omitempty"`
	UnlockAtLogin *UnlockAtLoginView `json:"unlockAtLogin,omitempty"`
	// Tunnel is the tunnel upgrade, on a host that can say (decision AX).
	Tunnel *TunnelView `json:"tunnel,omitempty"`
	// Children are the processes the daemon starts — the sync process and
	// the broker — on a host that has them (decision BO).
	Children []ChildView `json:"children,omitempty"`
	Error    string      `json:"error,omitempty"`
}

// ChildView is one of the processes the daemon starts (decision BO), as a
// surface says it: which, how it is in the daemon's word for it, and what a
// person has to do when one is blocked.
type ChildView struct {
	Name string `json:"name"`
	// State is "starting", "waiting", "running", "degraded", "blocked",
	// "restarting" or "stopped".
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Pid      int32  `json:"pid,omitempty"`
	Restarts int32  `json:"restarts,omitempty"`
	LastExit string `json:"lastExit,omitempty"`
}

// The child states a surface ranks: one that is blocked waits for a person,
// and one that is restarting is down until it is up again.
const (
	ChildBlocked    = "blocked"
	ChildRestarting = "restarting"
)

// TunnelView is the tunnel upgrade as the switch draws it (decision AX):
// whether the build has it, whether it is on and up, and the two sentences
// that go beside the switch, in the daemon's words so that every surface says
// the same thing.
type TunnelView struct {
	Available  bool   `json:"available"`
	Enabled    bool   `json:"enabled"`
	Running    bool   `json:"running"`
	Region     string `json:"region,omitempty"`
	Detail     string `json:"detail,omitempty"`
	DERPMapURL string `json:"derpMapUrl,omitempty"`
	Exposure   string `json:"exposure"`
	Metadata   string `json:"metadata"`
}

// tunnelView is a TunnelState as the switch draws it.
func tunnelView(state *ladulasv1.TunnelState) TunnelView {
	return TunnelView{
		Available:  state.GetAvailable(),
		Enabled:    state.GetEnabled(),
		Running:    state.GetRunning(),
		Region:     state.GetRegion(),
		Detail:     state.GetDetail(),
		DERPMapURL: state.GetDerpMapUrl(),
		Exposure:   state.GetExposure(),
		Metadata:   state.GetMetadata(),
	}
}

// ListenView is where the peer channel listens, as the process that bound it
// sees things (§8): the specification in force and what decided it, what is
// bound, what a peer is told to dial, and every address the automatic policy
// passed over with the reason it did (decision AH).
//
// It is the control socket's PeerListenState with the words already chosen,
// because the words are the point of the screen — "the tailnet and the local
// network addresses" is what somebody wants to read, not `local`, and the tier
// name is the same whether the machine has both kinds or one (decision AR).
type ListenView struct {
	Spec string `json:"spec"`
	// Source is what decided the specification: "flag", "stored" or
	// "automatic". SourceNote is the same fact as a sentence.
	Source      string `json:"source"`
	SourceNote  string `json:"sourceNote"`
	AllowPublic bool   `json:"allowPublic,omitempty"`
	// StoredSpec is the stored setting when there is one, in force or not. A
	// flag overriding a stored setting is the thing worth being able to see:
	// the two together are why a change somebody made yesterday does nothing.
	StoredSpec        string `json:"storedSpec,omitempty"`
	StoredAllowPublic bool   `json:"storedAllowPublic,omitempty"`
	// Bound is what is bound right now and Advertised what a peer is told to
	// dial. They differ by design (§8), and both are drawn.
	Bound      []string `json:"bound,omitempty"`
	Advertised []string `json:"advertised,omitempty"`
	// Tier is the automatic policy's choice as the daemon names it, and Chose
	// the same choice as a sentence, with what it costs when it costs something.
	Tier    string               `json:"tier,omitempty"`
	Chose   string               `json:"chose,omitempty"`
	Skipped []SkippedAddressView `json:"skipped,omitempty"`
	// Detail is why nothing is bound, when nothing is. Empty when the listener
	// is up.
	Detail string `json:"detail,omitempty"`
}

// SkippedAddressView is one address the automatic policy did not bind.
type SkippedAddressView struct {
	Address string `json:"address"`
	// Interface is the interface it was found on, empty when the address was
	// skipped for being in a tier a better one covered.
	Interface string `json:"interface,omitempty"`
	Reason    string `json:"reason"`
}

// ListenChangeView is what changing the listener answers with: the state as
// it now is, and what happened in a sentence — including the words "the
// previous addresses are back" when the new ones could not be bound, which is
// the half a screen has to show rather than the state alone.
type ListenChangeView struct {
	Listen ListenView `json:"listen"`
	Detail string     `json:"detail"`
}

// listenView chooses the words for a PeerListenState.
func listenView(state *ladulasv1.PeerListenState) ListenView {
	view := ListenView{
		Spec:              state.GetSpec(),
		AllowPublic:       state.GetAllowPublic(),
		StoredSpec:        state.GetStoredSpec(),
		StoredAllowPublic: state.GetStoredAllowPublic(),
		Bound:             state.GetBound(),
		Advertised:        state.GetAdvertised(),
		Tier:              state.GetTier(),
		Detail:            state.GetDetail(),
	}

	switch state.GetSource() {
	case ladulasv1.ListenSource_LISTEN_SOURCE_FLAG:
		view.Source = "flag"
		view.SourceNote = "Set by --peer-listen on the daemon, which beats " +
			"anything stored here."
	case ladulasv1.ListenSource_LISTEN_SOURCE_STORED:
		view.Source = "stored"
		view.SourceNote = "Set here, and kept in the store across restarts."
	case ladulasv1.ListenSource_LISTEN_SOURCE_AUTOMATIC,
		ladulasv1.ListenSource_LISTEN_SOURCE_UNSPECIFIED:
		view.Source = "automatic"
		view.SourceNote = "Nobody has said, so the policy decides."
	}

	if tier := state.GetTier(); tier != "" {
		view.Chose = tierWord(tier, state.GetBound())
	}

	for _, one := range state.GetSkipped() {
		view.Skipped = append(view.Skipped, SkippedAddressView{
			Address:   one.GetAddress(),
			Interface: one.GetInterface(),
			Reason:    one.GetReason(),
		})
	}

	return view
}

// tierWord says what the automatic policy chose and, for the tiers that mean
// something is missing, what that costs.
//
// The local tier is one tier covering two kinds of address (decision AR), and
// which kinds this machine actually has is the thing worth reading, so the
// bound list is looked at rather than the tier name repeated. The same words
// `ladulas listen` prints.
func tierWord(tier string, bound []string) string {
	switch tier {
	case transport.TierLocal:
		return localTierWord(bound)
	case transport.TierLoopback:
		if len(bound) == 0 {
			return "loopback"
		}

		return "loopback only — no peer on another machine can reach this " +
			"instance"
	case transport.TierExplicit:
		return "the addresses given"
	case transport.TierNone:
		return "nothing"
	}

	return tier
}

func localTierWord(bound []string) string {
	var tailnet, lan bool

	for _, address := range bound {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			continue
		}

		ip := net.ParseIP(host)

		switch {
		case ip == nil:
			continue
		case transport.IsTailnetIP(ip):
			tailnet = true
		default:
			lan = true
		}
	}

	switch {
	case tailnet && lan:
		return "the tailnet and the local network addresses"
	case tailnet:
		return "the tailnet addresses; there is no local network address here"
	case lan:
		return "the local network addresses; there is no tailnet here"
	}

	return "the tailnet and local network addresses"
}

// NearbyView is one machine showing a PIN on the local network, as a joining
// screen lists it (decision AW). The address is shown so that two entries can
// be told apart, not so that it can be typed.
type NearbyView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Interface string `json:"interface,omitempty"`
	Address   string `json:"address,omitempty"`
	// Duplicate is another listed machine with the same name. The screen
	// says so, and does not choose between them.
	Duplicate bool `json:"duplicate,omitempty"`
}

// JoinView is what a screen is told when a typed PIN or a pasted code reached
// the machine that displayed it: which confirmation to look for, when one was raised, and
// the daemon's own sentence about where things stand. The fingerprints are not
// here on purpose — they are on the card, beside the other side's, which is the
// only place comparing them means anything (§7).
type JoinView struct {
	RequestID string `json:"requestId,omitempty"`
	Message   string `json:"message,omitempty"`
}

// UnlockAtLoginView is whether this instance unlocks from the platform
// keychain at login, and whether the passphrase is still there behind it
// (decision I). It always should be: the keychain is enrolled beside a
// passphrase, never instead of one, and a screen that could not show the
// second fact could not honestly offer the first.
type UnlockAtLoginView struct {
	Enrolled           bool `json:"enrolled"`
	PassphraseWrapping bool `json:"passphraseWrapping"`
}

// SettingsView is the policy a settings screen draws: the signing budget in
// force, what it would go back to, and the range it may be moved within.
//
// It rides along on the instance view because a settings screen is drawn from
// one call and a second one would be a second thing to be out of date. The
// bounds come with it for the reason a grant offer carries its max_ttl
// (decision V): the surface draws the bound, the daemon owns it, and a surface
// that made its own up would offer something that is refused when it is used.
type SettingsView struct {
	SignTimeoutSeconds int64 `json:"signTimeoutSeconds"`
	// DefaultSignTimeoutSeconds is what it is when the policy says nothing, so
	// a screen can offer to put it back without knowing the number.
	DefaultSignTimeoutSeconds int64 `json:"defaultSignTimeoutSeconds"`
	MinSignTimeoutSeconds     int64 `json:"minSignTimeoutSeconds"`
	MaxSignTimeoutSeconds     int64 `json:"maxSignTimeoutSeconds"`
	// PolicyPath is the file being written, for a screen that says where the
	// setting ends up. Empty on a host that has no file to name.
	PolicyPath string `json:"policyPath,omitempty"`
	// MaxGrantSeconds is the longest promise the instance makes, so a clock
	// extending a grant stops where a clock granting one does (decision V).
	// The instance refuses anything past it whatever the screen drew.
	MaxGrantSeconds int64 `json:"maxGrantSeconds,omitempty"`
	// AnnounceAutoApprovals says whether a request decided without asking
	// raises a notification (decision CA).
	AnnounceAutoApprovals bool `json:"announceAutoApprovals"`
}

// EndorsementSummaryView is one promise another holder of a key has made about
// a machine, as a surface needs it (decision AG).
//
// It carries why it would not be acted on rather than being left out when it
// would not. An endorsement works whether or not this instance was told about
// it — the requester carries a copy and presents it — so a list that showed
// only the live ones would be a machine unable to say what it is honouring, and
// a promise nobody can see is a promise nobody can retract.
type EndorsementSummaryView struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Expires     string `json:"expires"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
	// Issuer is the holder that made the promise, and Requester the machine it
	// is about — both by name where there is one.
	Issuer    string `json:"issuer"`
	Requester string `json:"requester"`
	// Key is the fingerprint the promise is about, which is also the key that
	// signed it.
	Key      string `json:"key"`
	Received string `json:"received,omitempty"`
	// Published says a holder was told before the promise could be spent, as
	// opposed to it arriving on the request that spent it. The second is the
	// state publishing exists to avoid and cannot always reach.
	Published bool `json:"published,omitempty"`
	// Live says this instance would answer under it. InertBecause says why not
	// when it would not, in the store's own words.
	Live         bool   `json:"live"`
	InertBecause string `json:"inertBecause,omitempty"`

	UseCount   int `json:"useCount"`
	Unreported int `json:"unreported,omitempty"`
}

// RetractionSummaryView is one promise taken back, remembered until what it
// takes back would have expired anyway (decision AG).
type RetractionSummaryView struct {
	ID string `json:"id"`
	// Target is what it takes back, worded: one promise, or everything about
	// the key up to a moment.
	Target string `json:"target"`
	Key    string `json:"key"`
	Issuer string `json:"issuer"`
	Reason string `json:"reason,omitempty"`
	// Until is when it may be forgotten, which is not when it takes effect.
	Until   string `json:"until,omitempty"`
	UntilAt string `json:"untilAt,omitempty"`
}

// LocationView is one "this file lives here" row.
type LocationView struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

// GrantSummaryView is a live TTL grant.
//
// It says when it runs out twice. Expires is the sentence a table cell wants;
// ExpiresAt is the timestamp a shell counting down to it needs, and a host that
// wants the countdown should not have to parse the sentence to get it.
type GrantSummaryView struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Expires     string `json:"expires"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
	// CreatedAt is when the promise was made, so that a surface can say how
	// much of it is left as well as when it ends. Extending a promise moves
	// ExpiresAt and leaves this.
	CreatedAt string `json:"createdAt,omitempty"`
	// RequesterFingerprint is the instance the promise was made to: the
	// delegate's for one handed over, and the instance its scope names for
	// one kept here. Empty for a promise that names no instance. A surface
	// draws the machine's face from it and looks its name up among the
	// peers, since a kept promise records the fingerprint and not the name.
	RequesterFingerprint string `json:"requesterFingerprint,omitempty"`

	// Delegated says the promise was handed to the requester rather than kept
	// here (decision P), and Delegate names who has it. Worth saying on the
	// row, because it changes what revoking means: a grant kept here stops
	// answering at once, and a delegated one stops when its holder is next
	// reached — or when it expires, whichever comes first.
	Delegated bool   `json:"delegated,omitempty"`
	Delegate  string `json:"delegate,omitempty"`

	// RevokePending says somebody has revoked this and the machine holding it
	// could not be told, so it is still being honoured over there. It is the
	// one grant state a list must show rather than tidy away: dropping the row
	// would say the signing had stopped, and showing it unmarked would say it
	// was still wanted.
	RevokePending bool `json:"revokePending,omitempty"`

	// UseCount is everything done under it and Uses is the tail. A grant used
	// two hundred times is one row that says two hundred, and the individual
	// signatures belong behind it (decision P).
	UseCount int            `json:"useCount"`
	Uses     []GrantUseView `json:"uses,omitempty"`

	// EndedAt is set on a promise that no longer answers anything (decision
	// CD), and Revoked says it was taken back rather than run out.
	EndedAt string `json:"endedAt,omitempty"`
	Revoked bool   `json:"revoked,omitempty"`
}

// DelegationSummaryView is a standing permission this instance was given.
//
// It reads like a grant on purpose — the same identifier, the same expiry in
// both shapes, the same count of what has been done under it — because it is
// the same promise seen from the other end. What differs is what a reader can
// do about it: nothing here, except let it run out. Revoking is the approver's,
// which is why there is no button and why the row names who made it.
type DelegationSummaryView struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Expires     string `json:"expires"`
	ExpiresAt   string `json:"expiresAt,omitempty"`
	// Approver is the instance that made the promise, by name when it sent one
	// and by fingerprint when it did not.
	Approver string `json:"approver"`
	Received string `json:"received,omitempty"`
	// UseCount is everything self-approved under it; Unreported is how much of
	// that the approver has not been told about yet, which is a machine that
	// has been out of touch rather than a fault.
	UseCount   int `json:"useCount"`
	Unreported int `json:"unreported,omitempty"`
}

// GrantUseView is one signature a delegated grant covered.
//
// It is an account received rather than a decision made: this instance never
// saw the request and holds no signed artifact for it, and the surfaces say so
// rather than letting it sit in the activity list looking like something that
// was decided here (§18).
type GrantUseView struct {
	RequestID string `json:"requestId"`
	When      string `json:"when"`
	WhenAt    string `json:"whenAt,omitempty"`
	Kind      string `json:"kind"`
	Subject   string `json:"subject,omitempty"`
}

// ActivityView is a line of the "what has been happening" list.
type ActivityView struct {
	// When is the wall clock this instance rendered, and WhenAt is the instant
	// it rendered it from. A host that knows the user's time zone and clock
	// preference — a phone does; a Go runtime inside an app sandbox does not —
	// should draw WhenAt and ignore When.
	When   string `json:"when"`
	WhenAt string `json:"whenAt,omitempty"`
	// ID names the audit entry this row came from, and is what opens it again.
	// It is empty on a row the log has not been told about yet — the moment
	// between a decision and its line being written — and on a host that keeps
	// no log, where there is nothing to open.
	ID      string `json:"id,omitempty"`
	Title   string `json:"title"`
	Outcome string `json:"outcome"`
	// Requester is the instance that asked, by the name it gave, and
	// RequesterFingerprint its identity key's fingerprint: what a list draws
	// the asking machine's face from. Both are empty for a request that
	// named no instance.
	Requester            string `json:"requester,omitempty"`
	RequesterFingerprint string `json:"requesterFingerprint,omitempty"`
}

// ActivityDetailView is a decision opened again: the card as it stood, and what
// was done about it (§18).
type ActivityDetailView struct {
	ActivityView

	// Request is the card, rendered from the request the log kept. It carries no
	// grant options: the offer was made once.
	Request RequestView `json:"request"`
	// Decided says who answered and on what footing.
	Decided string `json:"decided,omitempty"`
	// Reason is the approver's own words for the decision.
	Reason string `json:"reason,omitempty"`
	// Prompt is the plain text the log recorded as having been shown, which is
	// the audit record itself rather than a rendering of it. It is worth having
	// beside the card for the same reason the log has it: it is what this
	// instance committed to having put in front of somebody (§9).
	Prompt string `json:"prompt,omitempty"`
}

// PendingView is a request still waiting for an answer.
//
// URL names the card that answers it, as /?request=<id>. It was the address
// of the viewer's approval popup, which a host opened to answer the request;
// that page went with the viewer's desktop screens (§12), and the field stayed
// because it is wire format: iOS and the Fyne desktop both read the id back
// out of it, the same way they read a pairing's. Opening it in the viewer now
// shows nothing.
type PendingView struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Subject string `json:"subject,omitempty"`
	Since   string `json:"since,omitempty"`
	URL     string `json:"url"`
	// Requester and RequesterFingerprint are the asking instance, as on
	// ActivityView.
	Requester            string `json:"requester,omitempty"`
	RequesterFingerprint string `json:"requesterFingerprint,omitempty"`
}

// borrowedKeyView renders one key that lives on a paired instance.
//
// The last-seen line is only put on the rows that need it. A key whose holder
// is there right now is described by "available" and nothing else; one whose
// holder is not needs to say how long ago it was, because a phone last seen a
// minute ago and a phone last seen in March want different things done.
func borrowedKeyView(key *ladulasv1.BorrowedKeyStatus) BorrowedKeyView {
	view := BorrowedKeyView{
		Label:       key.GetKey().GetLabel(),
		Fingerprint: key.GetKey().GetFingerprint(),
		Algorithm:   key.GetKey().GetAlgorithm(),
		Comment:     key.GetKey().GetComment(),
		Peer:        key.GetPeer(),
		Available:   key.GetAvailable(),
		HeldHere:    key.GetHeldHere(),
	}

	view.Caution, view.CautionDetail = caution(view.Algorithm)

	if seen := key.GetLastSeenAt(); seen != nil && !view.Available {
		view.LastSeen = seen.AsTime().Local().Format(time.RFC1123)
	}

	return view
}

// PairingSummaries renders the pairings under way for the status pane.
//
// It is here rather than in each host because both hosts have the same list to
// show and the same two things to say about a row: which of the two screens it
// is waiting for, and where to answer it if that screen is here.
func PairingSummaries(
	pairings []*ladulasv1.PendingPairingStatus,
) []PairingSummaryView {
	out := make([]PairingSummaryView, 0, len(pairings))

	for _, pairing := range pairings {
		view := PairingSummaryView{
			Session:          pairing.GetSessionId(),
			Name:             pairing.GetName(),
			Fingerprint:      pairing.GetFingerprint(),
			LocalFingerprint: pairing.GetLocalFingerprint(),
			Direction: describeDirections(
				pairing.GetMayApprove(), pairing.GetMayRequest()),
			State: "waiting for the other side",
		}

		if pairing.GetOurAnswer() ==
			ladulasv1.PairingAnswer_PAIRING_ANSWER_UNSPECIFIED {
			view.State = "waiting for you"

			if id := pairing.GetConfirmationRequestId(); id != "" {
				view.URL = "/?request=" + id
			}
		}

		out = append(out, view)
	}

	return out
}

// describeDirections says what a pairing would grant, in the words a listing
// should use. It is deliberately the short form: the card says it properly.
func describeDirections(mayApprove, mayRequest bool) string {
	switch {
	case mayApprove && mayRequest:
		return "approves for us, and asks us"
	case mayApprove:
		return "approves for us"
	case mayRequest:
		return "asks us"
	default:
		return "nothing yet"
	}
}

// kindName is the name a request kind has in the bridge JSON. They are the
// viewer's switch labels, so they are stable strings rather than the enum's
// own spelling.
func kindName(kind ladulasv1.RequestKind) string {
	switch kind {
	case ladulasv1.RequestKind_REQUEST_KIND_SSH_AUTH:
		return "ssh-auth"
	case ladulasv1.RequestKind_REQUEST_KIND_GIT_SIGN:
		return "git-sign"
	case ladulasv1.RequestKind_REQUEST_KIND_SSHSIG:
		return "sshsig"
	case ladulasv1.RequestKind_REQUEST_KIND_OPAQUE_SIGN:
		return "opaque-sign"
	case ladulasv1.RequestKind_REQUEST_KIND_KEY_LIST:
		return "key-list"
	case ladulasv1.RequestKind_REQUEST_KIND_PAIRING:
		return "pairing"
	case ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE:
		return "tool-use"
	case ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION:
		return "secret-resolution"
	case ladulasv1.RequestKind_REQUEST_KIND_GIT_HOLD:
		return "git-hold"
	case ladulasv1.RequestKind_REQUEST_KIND_RULE_PROTECT:
		return "rule-protect"
	case ladulasv1.RequestKind_REQUEST_KIND_STRICT_LIFT:
		return "strict-lift"
	case ladulasv1.RequestKind_REQUEST_KIND_UNSPECIFIED:
		return "unknown"
	default:
		return "unknown"
	}
}

func lineKindName(kind ladulasv1.GitDiffLineKind) string {
	switch kind {
	case ladulasv1.GitDiffLineKind_GIT_DIFF_LINE_KIND_ADDED:
		return "added"
	case ladulasv1.GitDiffLineKind_GIT_DIFF_LINE_KIND_REMOVED:
		return "removed"
	case ladulasv1.GitDiffLineKind_GIT_DIFF_LINE_KIND_NOTE:
		return "note"
	case ladulasv1.GitDiffLineKind_GIT_DIFF_LINE_KIND_CONTEXT:
		return "context"
	case ladulasv1.GitDiffLineKind_GIT_DIFF_LINE_KIND_UNSPECIFIED:
		return "context"
	default:
		return "context"
	}
}

// grantTrust is the note a grant offer carries when the promise it would make
// rests on something the requesting machine merely asserted (decision X). A
// grant is scoped on the repository a commit says it belongs to, and that is the
// peer's word: approving once, a person weighs it; a timed promise weighs it now
// and reuses that judgement until it expires, signing a later request that names
// the same repository without asking. The note says so before the promise is
// made rather than leaving it to be reconstructed from the asserted markers
// scattered down the card. It returns nil when nothing in the scope is asserted.
func grantTrust(msg *ladulasv1.ApprovalRequest) *GrantTrust {
	asserted := approval.AssertedScope(msg)
	if len(asserted) == 0 {
		return nil
	}

	who := msg.GetRequester().GetName()
	if who == "" {
		who = "the requester"
	}

	trust := &GrantTrust{
		Note: who + " reports this, and nothing here checks it. A one-off " +
			"approval weighs that word; a timed promise takes it on trust until " +
			"it expires.",
		Detail: "The key, the kind of request and who is asking are settled by " +
			"this machine. The repository a commit says it belongs to is " + who +
			"'s word — the card marks it “reported by the requester”. Approving " +
			"once, you weigh that word yourself. A timed promise weighs it now and " +
			"reuses your judgement: a later request from " + who + " that names the " +
			"same repository is signed without asking, whether or not it is really " +
			"that repository. Keep the promise as short as the work needs, and make " +
			"it only to a peer you would trust with this key whatever it claims.",
	}

	for _, fact := range asserted {
		trust.Facts = append(trust.Facts, DetailView{
			Label:    fact.Label,
			Value:    fact.Value,
			Asserted: fact.Asserted,
		})
	}

	return trust
}

// requestView renders a pending request for the viewer.
func requestView(req *approval.Request) RequestView {
	msg := req.Msg

	view := RequestView{
		ID:        msg.GetRequestId(),
		Kind:      kindName(msg.GetKind()),
		Title:     req.Prompt.Title,
		Subject:   req.Prompt.Subject,
		Warnings:  req.Prompt.Warnings,
		GrantOnly: msg.GetGrantOnly(),
	}

	if created := msg.GetCreatedAt(); created != nil {
		view.CreatedAt = created.AsTime().Format(time.RFC3339)
	}

	for _, detail := range req.Prompt.Details {
		view.Details = append(view.Details, DetailView{
			Label:    detail.Label,
			Value:    detail.Value,
			Asserted: detail.Asserted,
		})
	}

	// The offer names who a promise would be made to rather than describing it,
	// because that is what it is scoped to (decisions U and V) and because the
	// surface has to word two of them: the session, and the machine.
	if req.GrantMaxTTL > 0 {
		offer := GrantOffer{
			Session:    req.GrantSubject,
			Machine:    req.GrantMachine,
			MaxSeconds: int64(req.GrantMaxTTL / time.Second),
		}

		for _, ttl := range req.GrantTTLs {
			if ttl <= 0 || ttl > req.GrantMaxTTL {
				continue
			}

			offer.Suggestions = append(
				offer.Suggestions, int64(ttl/time.Second))
		}

		for _, place := range req.GrantPlaces() {
			offer.Places = append(offer.Places, GrantPlaceView{
				ID: place.ID, Name: place.Name, Here: place.Here,
			})
		}

		// A promise made to answer a peer's requests reuses a judgement about
		// the peer's word, so the surface says what that word is first (§9,
		// decision X). Only for a request from another machine: locally the
		// asserted context is this machine's own.
		if !msg.GetRequester().GetLocal() {
			offer.Trust = grantTrust(msg)
		}

		view.Grant = &offer
	}

	if key := msg.GetKey(); key != nil {
		view.Key = &KeyView{
			Label:       key.GetLabel(),
			Fingerprint: key.GetFingerprint(),
			Algorithm:   key.GetAlgorithm(),
			Comment:     key.GetComment(),
		}
	}

	if requester := msg.GetRequester(); requester != nil {
		view.Requester = &RequesterView{
			Name:     requester.GetName(),
			Local:    requester.GetLocal(),
			Headless: requester.GetHeadless(),
			Address:  requester.GetRemoteAddress(),
			Program:  programName(requester.GetProcess()),
			App:      approval.AskerName(requester.GetProcess()),
			Asker:    approval.AskerDetail(requester.GetProcess()),
			Chain:    approval.AskerChain(requester.GetProcess()),
		}
	}

	attachOperation(&view, msg)

	return view
}

func programName(process *ladulasv1.ClientProcess) string {
	if process == nil {
		return ""
	}

	if executable := process.GetExecutable(); executable != "" {
		return fmt.Sprintf("%s (pid %d)", executable, process.GetPid())
	}

	if pid := process.GetPid(); pid != 0 {
		return fmt.Sprintf("pid %d", pid)
	}

	return ""
}

func attachOperation(view *RequestView, msg *ladulasv1.ApprovalRequest) {
	switch {
	case msg.GetToolUse() != nil, msg.GetSecretResolution() != nil:
		agent := msg.GetToolUse().GetAgent()
		if agent == nil {
			agent = msg.GetSecretResolution().GetAgent()
		}

		refs, strict, vaultAddr := approval.HandedRefs(msg)

		view.Agent = &AgentView{
			Machine:       agent.GetMachine(),
			MachineProven: agent.GetMachineProven(),
			Session:       agent.GetSession(),
			Client:        agent.GetClient(),
			Secrets:       msg.GetSecretResolution() != nil,
			Refs:          refs,
			StrictRefs:    strict,
			VaultAddr:     vaultAddr,
		}

		for _, o := range keystore.StrictOffers(refs, strict, vaultAddr) {
			view.Agent.StrictOffers = append(view.Agent.StrictOffers,
				StrictOfferView{Label: o.Label, Folder: o.Folder})
		}
	case msg.GetSshAuth() != nil:
		view.SSHAuth = sshAuthView(msg.GetSshAuth(), msg.GetGrantOnly())
	case msg.GetSshsig() != nil:
		sig := msg.GetSshsig()

		view.Sshsig = &SshsigView{
			Namespace:     sig.GetNamespace(),
			HashAlgorithm: sig.GetHashAlgorithm(),
			Digest:        fmt.Sprintf("%x", sig.GetMessageDigest()),
		}

		if git := sig.GetGitContext(); git != nil {
			view.Git = gitView(git)
			view.Danger = !git.GetVerifiedAgainstPayload()
		}
	case msg.GetOpaqueSign() != nil:
		opaque := msg.GetOpaqueSign()

		view.Danger = true
		view.Opaque = &OpaqueView{
			Reason: opaque.GetReason(),
			Length: opaque.GetPayloadLength(),
			Digest: fmt.Sprintf("%x", opaque.GetPayloadSha256()),
		}
	case msg.GetPairing() != nil:
		pairing := msg.GetPairing()

		view.Pairing = &PairingView{
			Name:        pairing.GetPeerName(),
			Fingerprint: pairing.GetPeerFingerprint(),
			Address:     pairing.GetRemoteAddress(),
			MayApprove:  pairing.GetPeerMayApprove(),
			MayRequest:  pairing.GetPeerMayRequest(),
			// The tier, in the sentence every surface uses for it (decision
			// BF): the directions are what it implies, and what a person
			// agreeing to a pairing has to know is what the machine is.
			Direction: trust.TierOf(
				pairing.GetPeerMayApprove(), pairing.GetPeerMayRequest()).Describe(),
			LocalName:               pairing.GetLocalName(),
			LocalFingerprint:        pairing.GetLocalFingerprint(),
			InitiatedLocally:        pairing.GetInitiatedLocally(),
			KeyFromCode:             pairing.GetKeyFromCode(),
			Addresses:               pairing.GetPeerAddresses(),
			IntroducedBy:            pairing.GetIntroducedByName(),
			IntroducedByFingerprint: pairing.GetIntroducedByFingerprint(),
			FailedAttempts:          attemptViews(pairing.GetFailedAttempts()),
		}
	}
}

func attemptViews(attempts []*ladulasv1.PairingAttempt) []PairingAttemptView {
	views := make([]PairingAttemptView, 0, len(attempts))

	for _, attempt := range attempts {
		view := PairingAttemptView{
			Source:  attempt.GetSource(),
			Outcome: attempt.GetOutcome(),
		}

		if at := attempt.GetAt(); at != nil {
			view.At = at.AsTime().Format(time.RFC3339)
		}

		views = append(views, view)
	}

	if len(views) == 0 {
		return nil
	}

	return views
}

func sshAuthView(
	auth *ladulasv1.SshAuthRequest, grantOnly bool,
) *SSHAuthView {
	view := &SSHAuthView{
		Destination: auth.GetDestinationLabel(),
		Username:    auth.GetUsername(),
		Forwarded:   auth.GetForwarded(),
		Bound:       auth.GetBound(),
	}

	if host := auth.GetDestination(); host != nil {
		view.HostKey = host.GetFingerprint()
		view.Known = host.GetKnown()

		view.KnownHosts = "not found in known_hosts"
		if host.GetKnown() {
			view.KnownHosts = "matched in known_hosts"
		}

		// On a grant request the fingerprint was read off the server a moment
		// ago rather than proven inside a signature, because nothing has been
		// signed yet (decision AO). The card has to say which of the two it is:
		// "matched in known_hosts" is true either way and, on its own, invites
		// the reader to think the host has been established the way a login
		// establishes it. It cannot be spent on the wrong host — the promise is
		// matched against the proven key when a login happens — but the person
		// agreeing should know what they are looking at.
		if grantOnly && host.GetKnown() {
			view.KnownHosts = "matched in known_hosts; read from the server " +
				"just now, and checked against the signed payload when a " +
				"login actually happens"
		}
	}

	if chain := auth.GetBindingChain(); len(chain) > 1 {
		for _, binding := range chain {
			view.Path = append(view.Path, approval.DisplayHost(binding.GetHostKey()))
		}
	}

	return view
}

// messageBody is everything after the subject line, which is what a commit is
// being signed for beyond its one-line summary. Empty for a message that is
// only a subject, which is most of them.
func messageBody(message string) string {
	_, rest, found := strings.Cut(message, "\n")
	if !found {
		return ""
	}

	return strings.TrimSpace(rest)
}

func gitView(git *ladulasv1.GitContext) *GitView {
	object := git.GetParsed()

	view := &GitView{
		Verified:          git.GetVerifiedAgainstPayload(),
		VerificationError: git.GetVerificationError(),
		ObjectType:        git.GetObjectType(),
		Operation:         git.GetOperation(),
		Repository:        git.GetRepositoryPath(),
		OriginURL:         git.GetOriginUrl(),
		Branch:            git.GetBranch(),
		Project:           approval.SyncedProjectLine(git.GetSyncedProject()),
		Subject:           object.GetSubject(),
		Message:           object.GetMessage(),
		Body:              messageBody(object.GetMessage()),
		Author:            identityView(object.GetAuthor()),
		Committer:         identityView(object.GetCommitter()),
		Tagger:            identityView(object.GetTagger()),
		Tag:               object.GetTag(),
		TaggedObject:      object.GetTaggedObject(),
		TaggedType:        object.GetTaggedType(),
		Tree:              object.GetTree(),
		Parents:           object.GetParents(),
		Diff:              diffView(git.GetDiff()),
	}

	if view.Project != "" {
		view.ProjectCaution = approval.SyncedProjectCaution
	}

	for _, header := range object.GetExtraHeaders() {
		view.ExtraHeaders = append(view.ExtraHeaders, HeaderView{
			Name:  header.GetName(),
			Value: header.GetValue(),
		})
	}

	return view
}

func identityView(id *ladulasv1.GitIdentity) *IdentityView {
	if id == nil {
		return nil
	}

	view := &IdentityView{
		Name:     id.GetName(),
		Email:    id.GetEmail(),
		Timezone: id.GetTimezone(),
	}

	if when := id.GetTime(); when != nil {
		view.Time = when.AsTime().Format("2006-01-02 15:04:05")
	}

	return view
}

func diffView(diff *ladulasv1.GitDiff) *DiffView {
	if diff == nil {
		return nil
	}

	view := &DiffView{
		FilesChanged:   diff.GetFilesChanged(),
		Insertions:     diff.GetInsertions(),
		Deletions:      diff.GetDeletions(),
		Range:          diff.GetRange(),
		Truncated:      diff.GetTruncated(),
		TruncationNote: diff.GetTruncationNote(),
		Error:          diff.GetError(),
	}

	for _, file := range diff.GetFiles() {
		fileView := DiffFileView{
			OldPath:    file.GetOldPath(),
			NewPath:    file.GetNewPath(),
			Status:     file.GetStatus(),
			Insertions: file.GetInsertions(),
			Deletions:  file.GetDeletions(),
			Binary:     file.GetBinary(),
			ModeChange: file.GetModeChange(),
			Truncated:  file.GetTruncated(),
		}

		for _, hunk := range file.GetHunks() {
			hunkView := DiffHunkView{Header: hunk.GetHeader()}

			for _, line := range hunk.GetLines() {
				hunkView.Lines = append(hunkView.Lines, DiffLineView{
					Kind: lineKindName(line.GetKind()),
					Text: line.GetText(),
				})
			}

			fileView.Hunks = append(fileView.Hunks, hunkView)
		}

		view.Files = append(view.Files, fileView)
	}

	return view
}

// HumanDuration renders a grant TTL the way a button should read.
//
// It is the engine's own wording rather than a second one that agrees with it
// most of the time: the length in an answer's reason and the length in the
// grant's description are the same promise, and two renderers would eventually
// say it two ways.
func HumanDuration(d time.Duration) string {
	return approval.HumanDuration(d)
}

// delegationSummary renders a promise this instance holds and applies itself.
func delegationSummary(held Delegation) DelegationSummaryView {
	d := held.Delegation
	expires := d.GetExpiresAt().AsTime()

	view := DelegationSummaryView{
		ID:          d.GetDelegationId(),
		Description: d.GetDescription(),
		Expires:     expires.Local().Format(time.RFC1123),
		ExpiresAt:   expires.Format(time.RFC3339),
		Approver:    d.GetApproverName(),
		UseCount:    held.UseCount,
		Unreported:  held.Unreported,
	}

	if view.Approver == "" {
		view.Approver = d.GetApproverFingerprint()
	}

	if !held.ReceivedAt.IsZero() {
		view.Received = held.ReceivedAt.Format(time.RFC3339)
	}

	return view
}

// grantSummary renders a live grant, whichever half of decision P it is.
func endedGrantSummary(item *ladulasv1.EndedGrant) GrantSummaryView {
	view := grantSummary(item.GetGrant())
	view.EndedAt = item.GetEndedAt().AsTime().Format(time.RFC3339)
	view.Revoked = item.GetRevoked()
	// A revocation that was waiting to be delivered has been, or the grant
	// would still be live.
	view.RevokePending = false

	return view
}

func grantSummary(grant *ladulasv1.Grant) GrantSummaryView {
	expires := grant.GetExpiresAt().AsTime()

	view := GrantSummaryView{
		ID:          grant.GetGrantId(),
		Description: grant.GetDescription(),
		Expires:     expires.Local().Format(time.RFC1123),
		ExpiresAt:   expires.Format(time.RFC3339),
		Delegated:   grant.GetDelegated(),
		Delegate:    grant.GetDelegateName(),
		UseCount:    int(grant.GetUseCount()),

		RevokePending: grant.GetRevokePending(),

		RequesterFingerprint: grant.GetScope().GetRequesterInstanceId(),
	}

	if created := grant.GetCreatedAt(); created != nil {
		view.CreatedAt = created.AsTime().Format(time.RFC3339)
	}

	if view.Delegated {
		view.RequesterFingerprint = grant.GetDelegateFingerprint()
	}

	if view.Delegated && view.Delegate == "" {
		view.Delegate = grant.GetDelegateFingerprint()
	}

	// Newest first, because a list of what a promise has covered is read from
	// the end.
	uses := grant.GetRecentUses()

	for i := len(uses) - 1; i >= 0; i-- {
		use := uses[i]
		when := use.GetUsedAt().AsTime()

		view.Uses = append(view.Uses, GrantUseView{
			RequestID: use.GetRequestId(),
			When:      when.Local().Format("15:04:05"),
			WhenAt:    when.Format(time.RFC3339),
			Kind:      kindName(use.GetKind()),
			Subject:   use.GetSubject(),
		})
	}

	return view
}

// endorsementSummary renders one promise about a key for a surface.
func endorsementSummary(held Endorsement) EndorsementSummaryView {
	e := held.Endorsement
	expires := e.GetExpiresAt().AsTime()

	view := EndorsementSummaryView{
		ID:           e.GetEndorsementId(),
		Description:  e.GetDescription(),
		Expires:      expires.Local().Format(time.RFC1123),
		ExpiresAt:    expires.Format(time.RFC3339),
		Issuer:       named(e.GetIssuerName(), e.GetIssuerFingerprint()),
		Requester:    named(e.GetRequesterName(), e.GetRequesterFingerprint()),
		Key:          e.GetKeyFingerprint(),
		Published:    held.Published,
		Live:         held.InertBecause == "",
		InertBecause: held.InertBecause,
		UseCount:     held.UseCount,
		Unreported:   held.Unreported,
	}

	if !held.ReceivedAt.IsZero() {
		view.Received = held.ReceivedAt.Format(time.RFC3339)
	}

	return view
}

// retractionSummary renders one promise taken back.
func retractionSummary(held Retraction) RetractionSummaryView {
	r := held.Retraction

	view := RetractionSummaryView{
		ID:     r.GetRetractionId(),
		Key:    r.GetKeyFingerprint(),
		Issuer: named(r.GetIssuerName(), r.GetIssuerFingerprint()),
		Reason: r.GetReason(),
		Target: r.GetEndorsementId(),
	}

	if view.Target == "" {
		view.Target = "every promise made before " +
			r.GetIssuedBefore().AsTime().Local().Format(time.RFC1123)
	}

	if until := r.GetRememberUntil(); until != nil {
		view.Until = until.AsTime().Local().Format(time.RFC1123)
		view.UntilAt = until.AsTime().Format(time.RFC3339)
	}

	return view
}

// named is a name where there is one and a fingerprint where there is not,
// which is what every one of these views does with an instance.
func named(name, fingerprint string) string {
	if name != "" {
		return name
	}

	return fingerprint
}
