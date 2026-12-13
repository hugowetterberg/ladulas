package desktop

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// PairInterval is how often the Add a machine screen reads the invitation
// and the nearby list again while it is on screen: what happens to a PIN
// while it is up is the thing worth seeing, and the list is what somebody is
// choosing from. It is the viewer's two seconds.
const PairInterval = 2 * time.Second

// PairStage is which of its states the Add a machine screen is in. It is in
// one and never two: the question, or the PIN, or the PIN withdrawn.
type PairStage int

const (
	// PairChoosing is the question — what is this pairing for (decision
	// AD) — with the other end beside it: joining a machine that is
	// showing a PIN.
	PairChoosing PairStage = iota
	// PairDisplaying is a PIN on screen, with the other ways in under it.
	PairDisplaying
	// PairEnded is a PIN withdrawn because its attempts were spent
	// (decision AV): the screen says something is guessing and offers a new
	// PIN for the same pairing.
	PairEnded
)

// Intent is one answer to which tier a pairing puts the two machines in
// (decision BF, which replaced decision AD's three intents with the same three
// pairings named for what the machines are). Value is the core's word
// (`trust.Tier`); Detail is what the other machine will be told it agreed to.
// The type keeps AD's name because the screen still asks one question on one
// side, which is the part of AD that stands.
type Intent struct {
	Value  string
	Title  string
	Detail string
}

// Intents are the three answers, in the order somebody is most likely to want
// them.
var Intents = []Intent{
	{
		Value: "trusted",
		Title: "Both machines are trusted",
		Detail: "Two machines you sit at, or a phone: each approves for the other, " +
			"may use the other's keys and may administer it.",
	},
	{
		Value: "agent",
		Title: "It is an agent machine",
		Detail: "A build box or a server an agent runs on. It holds nothing, and " +
			"everything credentialed it does asks this machine.",
	},
	{
		Value: "this-agent",
		Title: "This is an agent machine",
		Detail: "This machine holds nothing; the one that joins is trusted, " +
			"approves for it and may administer it. Pair a phone this way on " +
			"a headless box.",
	},
}

// Bringing in the other machines (decision BV), under the tiers.
const (
	MeshChoice = "Bring in my other machines"
	// MeshButton is the home page's action beside Add a machine.
	MeshButton     = "Introduce them to each other"
	MeshChoiceNote = "Once paired, each machine introduces the other to the " +
		"machines it is trusted for. Your trusted machines each ask once, " +
		"with no code; agent machines accept."
)

// The screen's sentences, the viewer's, so that the two say the same while
// both exist.
const (
	// IntentNote is under the question.
	IntentNote = "Whichever you choose settles both machines: the one that joins " +
		"is shown what it means and either agrees or does not. Changing it " +
		"afterwards means removing the machine and pairing again."
	// NearbyNote heads the list of machines showing a PIN.
	NearbyNote = "Machines on this network showing a PIN right now. Pick the one " +
		"you are pairing with and type the PIN on its screen."
	// NearbyEmpty is the list with nothing in it, and what is usually why.
	NearbyEmpty = "Looking… nothing yet. If the other machine is showing a PIN " +
		"and does not appear, something between the two is dropping multicast " +
		"DNS — a firewall without UDP 5353, Wi-Fi client isolation, or a VPN. " +
		"Type its address below instead."
	// DuplicateWarning is two entries claiming one name, which the screen
	// shows and does not choose between (decision AW).
	DuplicateWarning = "Two machines on this network claim the same name, and " +
		"anything on it can announce any name. If you are not sure which is " +
		"the one you mean, pick neither and paste its full code below."
	// JoinNote is under the boxes for a PIN with an address, or a full code.
	JoinNote = "For a machine the list above does not have: type the PIN it is " +
		"showing and the address under it. The full code — the long string " +
		"under the PIN on the other machine — carries its address and " +
		"identity instead, so there is nothing else to type. Either way both " +
		"machines then show the same two fingerprints, and somebody at each " +
		"has to agree they match."
	// Joined is what a join that reached the other machine says when the
	// daemon had no sentence of its own.
	Joined = "The other machine answered. Compare the fingerprints on the card."
	// FullCodeNote is over the full code.
	FullCodeNote = "Or copy the full code into the other machine. It carries this " +
		"instance's identity and addresses, so nothing else needs typing."
	// OlderCodeLabel labels the ten characters (decision AV).
	OlderCodeLabel = "For older versions of Ladulås"
	// CompareNote is under what the joining machine agrees to.
	CompareNote = "Both machines will show the same two fingerprints, and somebody " +
		"at each of them has to agree they match. Nothing is written down " +
		"until then."
	// AttemptsWarning heads the failed attempts at a PIN on display.
	AttemptsWarning = "Somebody tried this code and got it wrong. If that was not " +
		"the machine you are pairing, look closely at the name on the card " +
		"that arrives."
	// TerminalJoin is the command that lists what is showing a PIN, and
	// TerminalJoinNote what it does.
	TerminalJoin     = "ladulas pair --join"
	TerminalJoinNote = "Lists the machines showing a PIN on the network, this one " +
		"among them, and asks for the PIN."
	// TerminalAddressNote is under the command with an address in it.
	TerminalAddressNote = "For when it does not show up there. The address is the " +
		"one this machine thinks is most likely to work; the rest are below."
	// TerminalOlderNote is under the command an older version runs.
	TerminalOlderNote = "The same from an older version of Ladulås, which cannot " +
		"take a PIN."
	// StillOnOffer is a Stop that did not reach the daemon: a code that
	// could not be withdrawn is one still on offer, and saying it stopped
	// would be the one wrong thing to say about a live secret.
	StillOnOffer = "It is still on offer — try again"
)

// ErrJoining is a second press while a join is in flight. One press is one
// attempt (decision AV): each is a guess the other machine counts.
var ErrJoining = errors.New("a join is already under way")

// PairingView is what the Add a machine screen draws, at one moment.
type PairingView struct {
	Stage PairStage
	// Invitation is the code on display, in PairDisplaying and PairEnded.
	Invitation bridge.InvitationView
	// Nearby is the list of machines showing a PIN, and NearbyAvailable
	// whether this host can list them at all: a host that cannot draws no
	// list rather than an empty one.
	Nearby          []bridge.NearbyView
	NearbyAvailable bool
	// Picked is the entry somebody picked from the list, when there is one
	// and it is still listed.
	Picked *bridge.NearbyView
}

// Duplicates says the list has two entries claiming one name, which is when
// DuplicateWarning is shown.
func (v PairingView) Duplicates() bool {
	for _, entry := range v.Nearby {
		if entry.Duplicate {
			return true
		}
	}

	return false
}

// Pairing is the Add a machine screen without the screen: which state it is
// in, the invitation on display, and the nearby list with the lease that
// keeps the host browsing for it (decision AW).
//
// It reads and writes through the bridge like every other screen. Its calls
// block on the daemon, so make them off the UI goroutine; View is the one
// that does not, and is what a screen draws from.
type Pairing struct {
	api *frontend.API
	// mesh is what the last PIN was asked for with, for Again (decision BV).
	mesh bool
	log  *slog.Logger

	// calls orders the calls to the daemon, so that leaving the screen
	// cannot be overtaken by a poll still on its way that would renew the
	// lease it just let go of. It is never taken on the UI goroutine.
	calls sync.Mutex

	mu         sync.Mutex
	invitation *bridge.InvitationView
	nearby     []bridge.NearbyView
	noNearby   bool
	browsing   bool
	picked     string
	joining    bool
	left       bool
}

// NewPairing is the screen's state, choosing, with nothing read yet.
func NewPairing(api *frontend.API, logger *slog.Logger) *Pairing {
	if logger == nil {
		logger = slog.Default()
	}

	return &Pairing{api: api, log: logger}
}

// View is what the screen draws now.
func (p *Pairing) View() PairingView {
	p.mu.Lock()
	defer p.mu.Unlock()

	view := PairingView{
		Nearby:          p.nearby,
		NearbyAvailable: !p.noNearby,
	}

	if p.invitation != nil {
		view.Invitation = *p.invitation

		view.Stage = PairDisplaying
		if p.invitation.Ended != "" {
			view.Stage = PairEnded
		}
	}

	for i := range p.nearby {
		if p.nearby[i].ID == p.picked {
			entry := p.nearby[i]
			view.Picked = &entry
		}
	}

	return view
}

// Load reads whether a code is already on display, so that leaving and
// coming back shows the code somebody is halfway through using rather than
// spending a second one on them.
func (p *Pairing) Load() error {
	p.calls.Lock()
	defer p.calls.Unlock()

	view, err := p.api.Invitation()

	switch {
	case status(err) == http.StatusNotFound:
		p.setInvitation(nil)

		return nil
	case err != nil:
		return err
	}

	p.setInvitation(&view)

	return nil
}

// Invite puts a PIN on screen for a pairing with this intent (decision AD).
// The list goes when the PIN comes up, since the list is on the question's
// side of the screen, so the host is told to stop looking.
func (p *Pairing) Invite(intent string, mesh bool) error {
	p.calls.Lock()
	defer p.calls.Unlock()

	if p.isLeft() {
		return nil
	}

	view, err := p.api.Invite(bridge.InviteBody{Intent: intent, NoMesh: !mesh})
	if err != nil {
		return err
	}

	p.setInvitation(&view)
	p.stopNearby()

	p.mu.Lock()
	p.mesh = mesh
	p.mu.Unlock()

	return nil
}

// Again is a new PIN for the pairing whose PIN was withdrawn: the question
// was answered, and nothing about guessing changes it.
func (p *Pairing) Again() error {
	p.mu.Lock()
	mesh := p.mesh
	p.mu.Unlock()

	return p.Invite(p.View().Invitation.Intent, mesh)
}

// Stop takes the code off display. A Stop that fails leaves the screen on
// the PIN, which is still live.
func (p *Pairing) Stop() error {
	p.calls.Lock()
	defer p.calls.Unlock()

	if err := p.api.StopInviting(); err != nil {
		return err
	}

	p.setInvitation(nil)

	return nil
}

// Refresh reads the invitation again while one is on screen, and says
// whether what the screen draws of it changed: what knocked at it, whether
// it was withdrawn, whether it is still there at all. Anything else is the
// same screen, and redrawing it would only take away somebody's selection.
func (p *Pairing) Refresh() (bool, error) {
	p.calls.Lock()
	defer p.calls.Unlock()

	if p.isLeft() {
		return false, nil
	}

	p.mu.Lock()
	before := p.invitation
	p.mu.Unlock()

	if before == nil {
		return false, nil
	}

	view, err := p.api.Invitation()

	switch {
	case status(err) == http.StatusNotFound:
		p.setInvitation(nil)

		return true, nil
	case err != nil:
		return false, err
	}

	p.setInvitation(&view)

	return invitationShape(view) != invitationShape(*before), nil
}

// RefreshNearby reads the list again while the question is on screen, which
// is also what keeps the host looking (decision AW), and says whether the
// list changed. Only the ids and the marks decide that: a redraw while
// somebody is choosing would move the row under the pointer.
//
// A host that cannot list answers 501, and the list goes away for good.
func (p *Pairing) RefreshNearby() bool {
	p.calls.Lock()
	defer p.calls.Unlock()

	p.mu.Lock()
	skip := p.left || p.noNearby || p.invitation != nil
	p.mu.Unlock()

	if skip {
		return false
	}

	entries, err := p.api.Nearby()

	p.mu.Lock()
	defer p.mu.Unlock()

	if status(err) == http.StatusNotImplemented {
		p.noNearby = true
		p.nearby = nil

		return true
	}

	if err != nil {
		return false
	}

	p.browsing = true

	changed := nearbyShape(entries) != nearbyShape(p.nearby)

	p.nearby = entries

	if !changed {
		return false
	}

	if !p.listed(p.picked) {
		p.picked = ""
	}

	return true
}

// Pick chooses an entry from the list, which is what reveals the box for
// its PIN. Picking another takes the first back.
func (p *Pairing) Pick(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.listed(id) {
		p.picked = id
	}
}

// JoinNearby joins the picked entry with the PIN it is showing. One call is
// one attempt at its one address; a second press while one is in flight is
// refused with ErrJoining rather than sent.
func (p *Pairing) JoinNearby(pin string) (bridge.JoinView, error) {
	p.mu.Lock()

	id := p.picked
	if id == "" {
		p.mu.Unlock()

		return bridge.JoinView{}, errors.New("pick a machine from the list first")
	}

	if p.joining {
		p.mu.Unlock()

		return bridge.JoinView{}, ErrJoining
	}

	p.joining = true
	p.mu.Unlock()

	defer p.doneJoining()

	p.calls.Lock()
	defer p.calls.Unlock()

	return p.api.Join(bridge.JoinBody{Code: strings.TrimSpace(pin), Nearby: id})
}

// Join dials a machine displaying a code: a PIN with the address beside it,
// or a full code, which carries its own (§7). It asks nothing about what the
// pairing is for, because the other side decided (decision AD).
func (p *Pairing) Join(code, address string) (bridge.JoinView, error) {
	p.mu.Lock()

	if p.joining {
		p.mu.Unlock()

		return bridge.JoinView{}, ErrJoining
	}

	p.joining = true
	p.mu.Unlock()

	defer p.doneJoining()

	p.calls.Lock()
	defer p.calls.Unlock()

	return p.api.Join(bridge.JoinBody{Code: code, Address: address})
}

// Leave is the screen going away: the code comes off display, because an
// invitation nobody is looking at is one nobody meant to leave open, and the
// host stops looking at the network now rather than when the lease runs out.
// Nothing is read or sent after it.
func (p *Pairing) Leave() {
	p.calls.Lock()
	defer p.calls.Unlock()

	p.mu.Lock()
	already := p.left
	p.left = true
	inviting := p.invitation != nil
	p.mu.Unlock()

	if already {
		return
	}

	if inviting {
		// Nobody to tell on screen about a failure: the screen is gone, and
		// the code runs out on its own clock.
		if err := p.api.StopInviting(); err != nil {
			p.log.Warn("the pairing code could not be taken off display",
				"error", err.Error())
		}
	}

	p.stopNearby()
}

// stopNearby lets go of the list's lease when this screen holds one. Call it
// with calls held.
func (p *Pairing) stopNearby() {
	p.mu.Lock()
	browsing := p.browsing
	p.browsing = false
	p.nearby = nil
	p.picked = ""
	p.mu.Unlock()

	if !browsing {
		return
	}

	// The lease ends the browse anyway within seconds; this only makes it
	// now, so a failure is worth a line in the log and nothing more.
	if err := p.api.StopNearby(); err != nil {
		p.log.Debug("stop looking for machines nearby", "error", err.Error())
	}
}

func (p *Pairing) setInvitation(view *bridge.InvitationView) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.invitation = view
}

func (p *Pairing) isLeft() bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.left
}

func (p *Pairing) doneJoining() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.joining = false
}

// listed says id is in the list. Call it with mu held.
func (p *Pairing) listed(id string) bool {
	if id == "" {
		return false
	}

	for _, entry := range p.nearby {
		if entry.ID == id {
			return true
		}
	}

	return false
}

// JoinedSays is what a join that reached the other machine says.
func JoinedSays(view bridge.JoinView) string {
	if view.Message != "" {
		return view.Message
	}

	return Joined
}

// Where is a nearby entry's second line: its address and interface, so that
// two entries can be told apart, and the mark on a duplicate.
func Where(entry bridge.NearbyView) string {
	where := entry.Address
	if entry.Interface != "" {
		where += " on " + entry.Interface
	}

	if entry.Duplicate {
		where += " — another machine has this name"
	}

	return where
}

// PINGroups is the PIN in the two groups it is displayed in, or the older
// code's when there is no PIN.
func PINGroups(view bridge.InvitationView) []string {
	pin := view.PIN
	if pin == "" {
		pin = view.Code
	}

	return strings.Fields(pin)
}

// Expiry is when the code stops working, as the sentence under the PIN, in
// the reader's own time zone: what it means is "look at the clock on the
// wall".
func Expiry(view bridge.InvitationView, loc *time.Location) string {
	at, err := time.Parse(time.RFC3339, view.ExpiresAt)
	if view.ExpiresAt == "" || err != nil {
		return "Good once, and then it is spent."
	}

	return "Good until " + at.In(loc).Format("15:04") + ", once, and then it is spent."
}

// AttemptLine is one failed attempt, as the list under the PIN says it.
func AttemptLine(attempt bridge.PairingAttemptView, loc *time.Location) string {
	line := attempt.Source + " — " + attempt.Outcome

	at, err := time.Parse(time.RFC3339, attempt.At)
	if attempt.At == "" || err != nil {
		return line
	}

	return at.In(loc).Format("15:04") + "  " + line
}

// JoinsAs is what the joining machine agrees to, in the invitation's own
// sentence.
func JoinsAs(view bridge.InvitationView) string {
	return "The machine that joins " + view.Direction
}

func invitationShape(view bridge.InvitationView) string {
	return strings.Join([]string{
		view.PIN, view.Ended, strings.Repeat("|", len(view.Attempts)),
	}, "\x00")
}

func nearbyShape(entries []bridge.NearbyView) string {
	var b strings.Builder

	for _, entry := range entries {
		b.WriteString(entry.ID)

		if entry.Duplicate {
			b.WriteString(":d")
		}

		b.WriteString("|")
	}

	return b.String()
}

// status is a bridge refusal's HTTP status, or 0.
func status(err error) int {
	var call *frontend.CallError
	if errors.As(err, &call) {
		return call.Status
	}

	return 0
}

// MeshDone says what introducing the machines did (decision BV).
func MeshDone(pairs int) string {
	switch pairs {
	case 0:
		return "Nothing to introduce: no two of these machines may be paired with each other."
	case 1:
		return "Introduced one pair. Each trusted machine asks once; agent machines accept."
	}

	return fmt.Sprintf("Introduced %d pairs. Pairs already paired are left as they are; "+
		"each trusted machine asks once about the rest.", pairs)
}
