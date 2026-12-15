package desktop

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The settings a window may change (decision AS) and the clock two sheets
// share, in the viewer's words.

// Clock is a length in hours and minutes between two bounds, with the
// lengths worth one press beside it: how long a signing request waits
// (decision AJ), and how much longer a promise runs (decision V). The two are
// the same question about the same kind of thing, and the grant picker
// asks it the same way. Use it on one goroutine.
//
// The daemon enforces the same bounds and refuses anything past them; the
// clock exists so that the window never draws a button that would be refused.
type Clock struct {
	Min, Max    int64
	Suggestions []Suggestion

	label   func(seconds int64) string
	hours   int64
	minutes int64
}

// Suggestion is one length worth a press.
type Suggestion struct {
	Seconds int64
	Label   string
}

// SetLength sets the hours and minutes, each held inside what Max allows.
func (c *Clock) SetLength(hours, minutes int64) {
	c.hours = min(max(hours, 0), c.MaxHours())
	c.minutes = min(max(minutes, 0), c.MaxMinutes())
}

// SetSeconds sets the length from a number of seconds, as a suggestion is
// given. What is under a minute is dropped: the clock counts minutes.
func (c *Clock) SetSeconds(seconds int64) {
	c.hours, c.minutes = 0, 0

	c.SetLength(seconds/3600, (seconds%3600)/60)
}

// Length is the hours and minutes as they stand.
func (c *Clock) Length() (hours, minutes int64) {
	return c.hours, c.minutes
}

// MaxHours is the most the hour field may hold.
func (c *Clock) MaxHours() int64 {
	return c.Max / 3600
}

// MaxMinutes is the most the minute field may hold with the hours as they
// stand.
func (c *Clock) MaxMinutes() int64 {
	if c.hours >= c.MaxHours() {
		return (c.Max % 3600) / 60
	}

	return 59
}

// Seconds is the length chosen.
func (c *Clock) Seconds() int64 {
	return c.hours*3600 + c.minutes*60
}

// Enabled says the length is inside the bounds.
func (c *Clock) Enabled() bool {
	seconds := c.Seconds()

	return seconds >= c.Min && seconds <= c.Max
}

// Label is the confirming button, saying what it would do.
func (c *Clock) Label() string {
	return c.label(c.Seconds())
}

// Duration is a length in the words a button uses: "1 hour 30 minutes", the
// core's words, so that a button and the record of what it did read alike.
func Duration(seconds int64) string {
	return bridge.HumanDuration(time.Duration(seconds) * time.Second)
}

// DefaultMaxGrantSeconds is the ceiling on extending a promise when the
// instance does not say its own: the viewer's day.
const DefaultMaxGrantSeconds = 24 * 3600

// Extending a promise (decision V).
const (
	ExtendTitle      = "Give the promise more time"
	ExtendClockLabel = "Hours and minutes, from now"
	ExtendButton     = "Extend"
)

// NewExtendClock is the clock for a promise: a minute to the longest promise
// the instance makes, starting at an hour, counted from now rather than added
// to what is left — which is what somebody setting a clock means, and what
// lets the grant offer's ceiling apply here too.
func NewExtendClock(settings *bridge.SettingsView) *Clock {
	limit := int64(DefaultMaxGrantSeconds)
	if settings != nil && settings.MaxGrantSeconds > 0 {
		limit = settings.MaxGrantSeconds
	}

	c := Clock{
		Min: minGrantSeconds,
		Max: limit,
		label: func(seconds int64) string {
			return "Run for " + Duration(seconds) + " from now"
		},
	}

	for _, seconds := range []int64{900, 3600, 4 * 3600, 8 * 3600} {
		if seconds <= limit {
			c.Suggestions = append(c.Suggestions, Suggestion{Seconds: seconds, Label: Duration(seconds)})
		}
	}

	c.SetSeconds(min(defaultSeconds, limit))

	return &c
}

// ExtendNote heads the sheet.
func ExtendNote(grant bridge.GrantSummaryView) string {
	return grant.Description + " — runs out " + grant.Expires + "."
}

// ExtendDelegatedNote is said for a promise held elsewhere, whose new time
// counts only once its holder has it. Empty for one kept here.
func ExtendDelegatedNote(grant bridge.GrantSummaryView) string {
	if !grant.Delegated {
		return ""
	}

	holder := grant.Delegate
	if holder == "" {
		holder = "a paired machine"
	}

	return "The promise is held by " + holder + ", which has to be reached for " +
		"the new time to count. If it cannot be, nothing changes and this says so."
}

// The signing budget (decision AJ).
const (
	ApprovalsHeading = "Approvals"
	// SettingsGeneralTab and SettingsSystemTab name two of Settings' tabs;
	// the other two are PeerChannelHeading and ApprovalsHeading.
	SettingsGeneralTab   = "General"
	SettingsSystemTab    = "System"
	SignTimeoutSheet     = "How long a signing request waits"
	SignTimeoutClock     = "Hours and minutes"
	SignTimeoutChange    = "Change"
	SignTimeoutSheetNote = "Requests already waiting keep the length they " +
		"started with. This is for the next one."
	SignTimeoutNote = "How long git and ssh-keygen block while somebody answers. " +
		"It is meant to be long: a request that gives up costs the commit, and " +
		"the person answering may be in another room. An SSH login keeps its " +
		"own much shorter budget, because the server at the other end is " +
		"counting too."
)

// SignTimeoutTitle is the card's title.
func SignTimeoutTitle(settings bridge.SettingsView) string {
	return "Signing requests wait up to " + Duration(settings.SignTimeoutSeconds)
}

// KeptIn is where the setting is written, or empty when the host has no file
// to name.
func KeptIn(settings bridge.SettingsView) string {
	if settings.PolicyPath == "" {
		return ""
	}

	return "Kept in " + settings.PolicyPath + "."
}

// NewSignTimeoutClock is the clock for the signing budget, starting at what
// it is, with the default among the suggestions and marked as the default: a
// default offered as a number nobody has to know is the difference between
// putting a setting back and guessing at what it was.
func NewSignTimeoutClock(settings bridge.SettingsView) *Clock {
	c := Clock{
		Min: settings.MinSignTimeoutSeconds,
		Max: settings.MaxSignTimeoutSeconds,
		label: func(seconds int64) string {
			return "Wait up to " + Duration(seconds)
		},
	}

	lengths := []int64{300, 900, 3600, 4 * 3600}

	if settings.DefaultSignTimeoutSeconds > 0 && !slices.Contains(lengths, settings.DefaultSignTimeoutSeconds) {
		lengths = append(lengths, settings.DefaultSignTimeoutSeconds)
	}

	slices.Sort(lengths)

	for _, seconds := range lengths {
		if seconds < c.Min || seconds > c.Max {
			continue
		}

		label := Duration(seconds)
		if seconds == settings.DefaultSignTimeoutSeconds {
			label += " (the default)"
		}

		c.Suggestions = append(c.Suggestions, Suggestion{Seconds: seconds, Label: label})
	}

	c.SetSeconds(settings.SignTimeoutSeconds)

	return &c
}

// SignTimeoutBody is what Save sends.
func SignTimeoutBody(c *Clock) bridge.SignTimeoutBody {
	seconds := c.Seconds()

	return bridge.SignTimeoutBody{Seconds: &seconds}
}

// UnlockAtLoginOf is whether the store opens from the platform keychain at
// login (decision I), and the way to change it. The button's note says what
// enrolling costs before it is pressed: anybody logged in as this user then
// has an unsealed store without typing anything.
func UnlockAtLoginOf(view bridge.UnlockAtLoginView) Toggle {
	t := Toggle{
		Title:  "Asks for the passphrase after every restart",
		Button: "Unlock at login",
		Note: "Enrolling copies the key that opens the store into the login " +
			"keychain. The daemon then comes up unsealed with nothing typed — and " +
			"so does anybody logged in as this user. The passphrase keeps " +
			"working beside it.",
	}

	if view.Enrolled {
		t = Toggle{
			Title:  "Unlocks from the keychain at login",
			Button: "Stop unlocking at login",
			Note: "The key that opens the store is in the login keychain, so the " +
				"daemon comes up unsealed with nothing typed. Anybody logged in " +
				"as this user has that; the passphrase still works beside it.",
		}
	}

	if !view.PassphraseWrapping {
		t.Warning = "The passphrase no longer opens this store, which should not " +
			"be possible. Do not unenrol the keychain until it does."
	}

	return t
}

// UnlockAtLoginBody is what the button sends: the opposite of what is.
func UnlockAtLoginBody(view bridge.UnlockAtLoginView) bridge.UnlockAtLoginBody {
	enrol := !view.Enrolled

	return bridge.UnlockAtLoginBody{Enrol: &enrol}
}

// The peer channel (§8).
const PeerChannelHeading = "The peer channel"

// TunnelOf is the tunnel upgrade's switch (decision AX). The two sentences
// beside it are the daemon's, TunnelView's Exposure and Metadata, and are
// drawn beside the button rather than behind anything: the switch and its
// price are one decision.
func TunnelOf(tunnel bridge.TunnelView) Toggle {
	t := Toggle{Button: "Turn the tunnel on", Note: tunnel.Exposure, More: tunnel.Metadata}

	switch {
	case !tunnel.Available:
		t.Title = "This build has no tunnel"
	case !tunnel.Enabled:
		t.Title = "The tunnel is off — peers are reached at their addresses only"
	case tunnel.Running:
		t.Title = "The tunnel is on, through DERP region " + tunnel.Region
	default:
		t.Title = "The tunnel is on and not up yet"
		if tunnel.Detail != "" {
			t.Title += " — " + tunnel.Detail
		}
	}

	if tunnel.Enabled {
		t.Button = "Turn the tunnel off"
	}

	return t
}

// TunnelSwitchable says the switch may be pressed: a build without the
// tunnel can still turn off one somebody turned on, and nothing else.
func TunnelSwitchable(tunnel bridge.TunnelView) bool {
	return tunnel.Available || tunnel.Enabled
}

// TunnelBody is what the switch sends.
func TunnelBody(tunnel bridge.TunnelView) bridge.TunnelBody {
	enabled := !tunnel.Enabled

	return bridge.TunnelBody{Enabled: &enabled}
}

// ListenTitle is the listen card's title.
func ListenTitle(listen bridge.ListenView) string {
	count := len(listen.Bound)

	switch {
	case listen.Detail != "" && count == 0:
		return "Not listening — " + listen.Detail
	case count == 0:
		return "Not listening"
	case count == 1:
		return "Listening on 1 address"
	default:
		return "Listening on " + strconv.Itoa(count) + " addresses"
	}
}

// ListenFacts are what `ladulas listen` prints: the setting, a stored one the
// daemon's flag beats, what the policy chose, what is bound and what a peer
// is told to dial — not the same list, by design — and why nothing is bound.
func ListenFacts(listen bridge.ListenView) []Fact {
	facts := []Fact{{Label: "Setting", Value: listen.Spec}}

	if listen.StoredSpec != "" && listen.Source != "stored" {
		facts = append(facts, Fact{
			Label: "Stored",
			Value: listen.StoredSpec + " — not in force; the daemon's flag wins",
		})
	}

	if listen.AllowPublic {
		facts = append(facts, Fact{Label: "Public", Value: "allowed"})
	}

	if listen.Chose != "" {
		facts = append(facts, Fact{Label: "Chose", Value: listen.Chose})
	}

	facts = appendList(facts, "Bound", listen.Bound)
	facts = appendList(facts, "Peers dial", listen.Advertised)

	if listen.Detail != "" {
		facts = append(facts, Fact{Label: "Not bound", Value: listen.Detail})
	}

	return facts
}

func appendList(facts []Fact, label string, values []string) []Fact {
	for i, value := range values {
		l := ""
		if i == 0 {
			l = label
		}

		facts = append(facts, Fact{Label: l, Value: value, Mono: true})
	}

	return facts
}

// PassedOver is the line under an address the automatic policy did not bind.
func PassedOver(skipped bridge.SkippedAddressView) string {
	if skipped.Interface == "" {
		return skipped.Reason
	}

	return skipped.Interface + " — " + skipped.Reason
}

// The listen sheet.
const (
	ListenChange      = "Change"
	PassedOverHeading = "Passed over:"
	ListenSheetTitle  = "Where the peer channel listens"
	ListenSheetNote   = "The automatic policy binds the tailnet and the local " +
		"network together, whichever the machine has, and passes over container " +
		"and virtual machine interfaces. Addresses typed here are bound instead, " +
		"and remembered across restarts. A --peer-listen flag on the daemon " +
		"still wins, and the screen says so when it does."
	ListenAuto        = "Use the automatic policy"
	ListenOff         = "Switch peering off"
	ListenAddresses   = "Addresses"
	ListenPlaceholder = "0.0.0.0:7443, or a host, a host:port, or a bare port"
	ListenPublic      = "Allow an address reachable from outside the local network"
	ListenSet         = "Listen on these addresses"
	ListenStored      = "The stored setting"
	ListenClear       = "Forget the stored setting"
	ListenNeedsSpec   = "Type an address, or use one of the buttons above."
)

// ListenStoredNote says what forgetting the stored setting would do, which is
// not the same as asking for the automatic policy: a stored `auto` outranks a
// daemon started with no flag, while a cleared setting leaves the decision
// where it was.
func ListenStoredNote(listen bridge.ListenView) string {
	if listen.StoredSpec == "" {
		return "Nothing is stored; the daemon's flag or the policy decides."
	}

	return "Stored: " + listen.StoredSpec + ". Forgetting it leaves the decision " +
		"to the daemon's flag, or to the policy when there is none."
}

// ListenTyped is what the addresses field starts with: the addresses
// somebody typed before, when those are what is in force.
func ListenTyped(listen bridge.ListenView) string {
	if listen.Source == "stored" && listen.Tier == "explicit" {
		return listen.Spec
	}

	return ""
}

// ListenSpecBody is the body for typed addresses, and false when nothing was
// typed — the buttons above are for the automatic policy and for off.
func ListenSpecBody(typed string, allowPublic bool) (bridge.ListenBody, bool) {
	spec := strings.TrimSpace(typed)
	if spec == "" {
		return bridge.ListenBody{}, false
	}

	return bridge.ListenBody{Spec: spec, AllowPublic: allowPublic}, true
}

// The listen sheet's other three bodies.
var (
	ListenAutoBody  = bridge.ListenBody{Spec: "auto"}
	ListenOffBody   = bridge.ListenBody{Spec: "off"}
	ListenClearBody = bridge.ListenBody{Clear: true}
)

// ListenSaid is the daemon's sentence about a change, which is the result and
// stays on screen: it is the one place "the previous addresses are back" is
// said.
func ListenSaid(change bridge.ListenChangeView) string {
	detail := change.Detail
	if detail == "" {
		detail = "done"
	}

	return Capitalise(detail) + "."
}

// The announcement setting (decision CA).
const (
	AnnounceChoice = "Notify me when a request is approved without asking"
	AnnounceNote   = "A grant, a key parked by its own session, or an allow rule " +
		"answers most requests without asking anybody. Each one is in the " +
		"activity list either way; this raises a notification for it too. A " +
		"policy rule that sets notify is announced whatever this says."
)

// AnnounceDone is the toast after the setting changed.
func AnnounceDone(on bool) string {
	if on {
		return "Approvals without asking are announced"
	}

	return "Approvals without asking are only recorded"
}
