package bridge

// The bodies the API's POST routes read. They are exported so that a Go shell
// can call the bridge with types rather than maps (internal/frontend's API);
// the JSON is the contract every other caller — the viewer, the phones'
// webviews — already speaks, and these are its spelling in Go.
//
// A field that is a pointer is one the handler refuses when it is missing,
// because a missing field and a deliberate zero read alike in JSON and one of
// them would do something nobody meant.

// AnswerBody is what a surface sends back: the decision, and the promise that
// goes with it when there is one.
type AnswerBody struct {
	Decision     string `json:"decision"`
	GrantSeconds int64  `json:"grantSeconds"`
	// GrantScope is how far the promise reaches: "session" (the default, and
	// the narrower) or "machine" (decision V).
	GrantScope string `json:"grantScope"`
	// GrantPlace is where the promise is kept: the id of one of the offer's
	// places (decision BY). Empty, or one not on offer, is the default.
	GrantPlace string `json:"grantPlace,omitempty"`
}

// DiffBody asks for the rest of a truncated diff. An empty path means the
// whole of it.
type DiffBody struct {
	Path string `json:"path"`
}

// StrictBody names the marks to set from a card's strict offers, by their
// labels (decision BS). It says nothing about lifting, because nothing from a
// card may lift a mark.
type StrictBody struct {
	Marks []string `json:"marks"`
}

// SignTimeoutBody is the signing budget, in seconds.
type SignTimeoutBody struct {
	Seconds *int64 `json:"seconds"`
}

// AnnounceBody says whether requests decided without asking are announced
// (decision CA).
type AnnounceBody struct {
	Enabled *bool `json:"enabled"`
}

// ListenBody is where the peer channel should listen, or a request to clear
// the stored setting. Exactly one of Spec and Clear.
type ListenBody struct {
	Spec        string `json:"spec"`
	AllowPublic bool   `json:"allowPublic"`
	Clear       bool   `json:"clear"`
}

// TunnelBody turns the tunnel upgrade on or off (decision AX).
type TunnelBody struct {
	Enabled *bool `json:"enabled"`
}

// UnlockAtLoginBody enrols the platform keychain or forgets it (decision I).
type UnlockAtLoginBody struct {
	Enrol *bool `json:"enrol"`
}

// UnlockBody carries the store passphrase. The handler wipes its copy once
// the store has had it (§14).
type UnlockBody struct {
	Passphrase []byte `json:"passphrase"`
}

// LockBody locks the store, or seals it.
type LockBody struct {
	Seal bool `json:"seal"`
}

// PeerBody names a paired machine, for the call that forgets it.
type PeerBody struct {
	Peer string `json:"peer"`
	// Cascade, on a revocation, revokes as well the machines this one
	// introduced here (decision BV).
	Cascade bool `json:"cascade,omitempty"`
}

// RenamePeerBody changes what a paired machine is called here.
type RenamePeerBody struct {
	Peer string `json:"peer"`
	Name string `json:"name"`
}

// PeerKeysBody is which of this instance's keys a paired machine may use: the
// state wanted, not a change to it.
type PeerKeysBody struct {
	Peer    string   `json:"peer"`
	AllKeys *bool    `json:"allKeys"`
	Keys    []string `json:"keys"`
}

// InviteBody is what a pairing is for (decision AD).
type InviteBody struct {
	Intent string `json:"intent"`
	// NoMesh pairs the two machines alone, without bringing in their other
	// machines once they are paired (decision BV). Unset is the default:
	// bring them in.
	NoMesh bool `json:"noMesh,omitempty"`
}

// JoinBody dials a machine displaying a code: by address, or by an entry from
// the nearby list (decision AW), never both.
type JoinBody struct {
	Code    string `json:"code"`
	Address string `json:"address"`
	// Nearby is an entry from the list, instead of an address
	// (decision AW).
	Nearby string `json:"nearby"`
}

// GenerateKeyBody makes a key in the instance's store.
type GenerateKeyBody struct {
	Label   string `json:"label"`
	Comment string `json:"comment"`
}

// KeyBody names a key by label or fingerprint, for the calls that remove a
// stored key or forget a parked one.
type KeyBody struct {
	Key string `json:"key"`
}

// KeyAgentUseBody puts a key into the agent's identity list or takes it out
// (decision T).
type KeyAgentUseBody struct {
	Key      string `json:"key"`
	AgentUse *bool  `json:"agentUse"`
}

// KeyEnabledBody turns a key off, or back on.
type KeyEnabledBody struct {
	Key     string `json:"key"`
	Enabled *bool  `json:"enabled"`
}

// SendKeyBody hands a portable key to a paired machine (decision S). The
// passphrase is the caller's to wipe; the handler wipes its own copy.
type SendKeyBody struct {
	Key        string `json:"key"`
	Peer       string `json:"peer"`
	Passphrase []byte `json:"passphrase"`
}

// KeyOfferAnswerBody takes an offered key into the store, or forgets it.
type KeyOfferAnswerBody struct {
	Accept bool   `json:"accept"`
	Label  string `json:"label"`
}

// RetractEndorsementBody takes back a promise another holder of a key made
// about a machine (decision AG).
type RetractEndorsementBody struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// ExtendGrantBody gives a promise more time, counted from now.
type ExtendGrantBody struct {
	Seconds int64 `json:"seconds"`
}

// RetractedView is what retracting an endorsement answers with: the holders
// that were told, and the ones that could not be reached and so go on keeping
// the promise.
type RetractedView struct {
	Told      []string `json:"told"`
	Unreached []string `json:"unreached"`
}
