package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// The messages the host sends in. Everything that happens to this program
// happens on the one goroutine bubbletea runs Update on, which is what lets the
// presenter be called from whichever goroutine is deciding a request.
type (
	presentMsg struct {
		id    string
		since time.Time
		view  bridge.RequestView
	}
	dismissMsg  struct{ id string }
	attachedMsg bool
	answeredMsg struct {
		id       string
		approved bool
		err      error
	}
	diffMsg struct {
		id   string
		diff bridge.DiffView
		err  error
	}
	stateMsg struct {
		settings *bridge.SettingsView
		lock     *bridge.LockView
	}
	unlockedMsg struct {
		lock bridge.LockView
		err  error
	}
	ruleMsg struct {
		id    string
		rules frontend.ToolRules
		saved bool
		err   error
	}
	troubleMsg  struct{ text string }
	announceMsg struct{ activity bridge.ActivityView }
	tickMsg     time.Time
	// armTickMsg redraws the arming bar while the card in front arms.
	armTickMsg struct{}
)

// mode is what the bottom of the screen is asking.
type mode int

const (
	modeCard mode = iota
	modeGrant
	modeHelp
	modeUnlock
	modeFiles
	modeDiff
	// modeRules is the rule editor (ruleedit.go), which takes the body.
	modeRules
	// modeTools is the Tools pages (tools.go), which take the body.
	modeTools
)

// card is one request in front of somebody, and how far they have read.
//
// The rows are rebuilt rather than scrolled over, because the two things that
// change them — the width and which files are open — change what a line *is*.
// A cached render with a width beside it is the whole of the bookkeeping that
// needs.
type card struct {
	id    string
	since time.Time
	view  bridge.RequestView

	scroll int
	// reading is the file whose diff is on screen, or -1 when the card is. It
	// is what makes `enter` safe to use for approving: the key means approve on
	// the card and "close this" while somebody is reading a change, and the two
	// are different screens rather than two meanings of one.
	reading int
	// diffScroll is how far into that file somebody has read, kept per card so
	// that leaving a file and coming back does not start again.
	diffScroll int

	lines []string
	width int

	answering bool
	// arm is the card's arming (decision BT): from when it came to the
	// front, and again when the terminal gets the focus back. early is the
	// last approving key it ignored, which is what tells a key held down
	// from one pressed again.
	arm   *desktop.Arm
	early time.Time
	// proposed is the rule `A` would save, once it has been shown: the
	// second press saves it (decision BC).
	proposed *frontend.ToolRule
	note     string
	noteErr  bool

	grant  grantForm
	picker filePicker
}

// filePicker is the list of files, open over the card.
//
// It is a dialog rather than a cursor living in the card, and that is the whole
// design: the card is a thing you scroll, and one set of keys that sometimes
// scrolls and sometimes moves between files is two programs sharing a keyboard.
// It shipped as the cursor, briefly, and the cursor could only be moved with
// keys nobody found.
type filePicker struct {
	at     int
	scroll int
	// filter narrows the list by substring, because the change this is for is a
	// commit touching thirty files and the answer to "where is the one I care
	// about" should be typing part of its name.
	filter []rune
}

// grantForm is "approve for a while" as two questions (decision V): who the
// promise is made to, and how long it runs.
type grantForm struct {
	// field is 0 for the reach, 1 for the length, and 2 for where the
	// promise is kept when there is a choice (decision BY).
	field   int
	machine bool
	seconds int64
	place   int
}

// fields is how many questions the form asks of this offer.
func (f grantForm) fields(offer *bridge.GrantOffer) int {
	if len(offer.Places) > 1 {
		return 3
	}

	return 2
}

type model struct {
	api *frontend.API
	// rules writes tool rules (decision BC), straight to the control socket:
	// the bridge, which a phone serves too, has no route for it.
	rules  ruleWriter
	socket string
	st     *styles

	// editor is the rule editor while it is open.
	editor *ruleEditor
	// taker tells the agent machines that this one executes for them
	// (decision BE); the front end is one.
	taker executionTaker

	// tools is what this machine publishes and the secrets it names
	// (decision BQ), straight to the control socket as the rules are; the
	// front end is one. screen is the Tools pages once they have been
	// opened.
	tools  desktop.Tools
	screen *toolsScreen
	// projects lists the projects this machine syncs, for where a command
	// may run (decision BK); nil when ladulas-sync cannot be reached.
	projects func() ([]string, error)

	width  int
	height int

	attached bool
	queue    []*card
	sel      int

	settings *bridge.SettingsView
	lock     *bridge.LockView

	// in is the instance as the Observe stream has told it (decision CE),
	// assembled a topic at a time; lock and settings are drawn from it.
	// observing says the stream has said the store's state, and is the only
	// word on it until it breaks. watch hands the stream the topics the
	// screen draws, and watching is the set it was last handed.
	in        bridge.InstanceView
	observing bool
	watch     func([]desktop.Topic)
	watching  []desktop.Topic

	mode       mode
	helpScroll int
	// helpFrom is the screen the key table closes back onto.
	helpFrom mode
	// typed is the passphrase being entered, held as runes so that a backspace
	// takes off a character rather than a byte. It is cleared the moment it has
	// been sent, and never goes near the log.
	typed       []rune
	unlocking   bool
	status      string
	statusErr   bool
	quitConfirm bool

	// answered remembers the requests this terminal settled, so that the
	// dismissal that follows is not reported as somebody else having answered.
	answered map[string]bool

	now time.Time

	// clock is the time arming is measured by: time.Now, unless a test
	// stands it still. front is the card arming was last started for, and
	// armTicking says a redraw of its bar is on its way.
	clock      func() time.Time
	front      string
	armTicking bool
	// repeat says the key being handled is an auto-repeat, where the
	// terminal says so.
	repeat bool
}

func newModel(api *frontend.API, socket string) *model {
	return &model{
		api:      api,
		socket:   socket,
		st:       newStyles(),
		width:    80,
		height:   24,
		answered: map[string]bool{},
		now:      time.Now(),
	}
}

func (m *model) Init() tea.Cmd {
	return tickCmd()
}

func tickCmd() tea.Cmd {
	return tea.Tick(tick, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

// stateCmd asks the daemon the two things this screen says about it when there
// is nothing on it: how long a request will wait, and whether one could be
// answered at all. The Observe stream tells both (observe.go); this is for
// while it is down, read once when the stream breaks or the approval stream
// attaches without it, never on a clock.
//
// Both are allowed to fail without a word. A daemon that is not up yet has
// neither to give, which is an ordinary state here — the header already says
// "not attached" — and a line about it would be a line about something the
// screen has said better.
func (m *model) stateCmd() tea.Cmd {
	return func() tea.Msg {
		var msg stateMsg

		if view, err := m.api.Settings(); err == nil {
			msg.settings = &view
		}

		if view, err := m.api.LockState(); err == nil {
			msg.lock = &view
		}

		return msg
	}
}

// Update is every message, and after it the arming of whatever card is in
// front: started when a card comes to the front, and redrawn while it fills.
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	model, cmd := m.update(msg)

	m.armFront()
	m.watchTopics()

	if tick := m.armTick(); tick != nil {
		cmd = tea.Batch(cmd, tick)
	}

	return model, cmd
}

func (m *model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case armTickMsg:
		m.armTicking = false

		return m, nil

	case tea.FocusMsg:
		// Coming back from another window is what arming is for: a key
		// meant for the window that just lost the focus (decision BT).
		if item := m.current(); item != nil && item.arm != nil {
			item.arm.Rearm(m.clockNow())
		}

		return m, nil

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

		return m, nil

	case tickMsg:
		m.now = time.Time(msg)

		return m, tickCmd()

	case attachedMsg:
		m.attached = bool(msg)

		if m.attached && !m.observing {
			// Both are the daemon's, so they are worth asking for once
			// there is a daemon to ask — unless the stream has already
			// said them, and says them from here on.
			return m, m.stateCmd()
		}

		return m, nil

	case stateMsg:
		m.stated(msg)

		return m, nil

	case observedMsg:
		return m, m.observed(msg.event)

	case observeLostMsg:
		return m, m.observeLost()

	case presentMsg:
		m.present(msg)

		return m, nil

	case dismissMsg:
		m.dismiss(msg.id)

		return m, nil

	case answeredMsg:
		return m, m.settled(msg)

	case ruleMsg:
		return m, m.ruled(msg)

	case diffMsg:
		m.replaceDiff(msg)

		return m, nil

	case troubleMsg:
		m.complain(msg.text)

		return m, nil

	case announceMsg:
		m.say(fmt.Sprintf("%s — %s",
			msg.activity.Outcome, msg.activity.Title))

		return m, nil

	case unlockedMsg:
		m.unlocked(msg)

		return m, nil

	case tookMsg:
		m.took(msg)

		return m, nil

	case rulesListMsg:
		return m, m.listed(msg)

	case ruleCheckMsg:
		m.formChecked(msg)

		return m, nil

	case toolsReadMsg:
		m.toolsRead(msg)

		return m, nil

	case vaultHealthMsg:
		m.vaultChecked(msg)

		return m, nil

	case strictMsg:
		return m, m.strictSet(msg)

	case entrySavedMsg:
		return m, m.entrySaved(msg)

	case secretWrittenMsg:
		return m, m.secretWritten(msg)

	case projectsMsg:
		m.projectsListed(msg)

		return m, nil

	case tea.KeyPressMsg:
		m.repeat = msg.IsRepeat

		return m.key(msg)

	case tea.PasteMsg:
		return m.paste(msg.Content)
	}

	return m, nil
}

// paste is text arriving as a paste rather than as keys. Bubble Tea v1 handed
// it over as typed runes and the two typing fields took it that way; v2 sends
// it on its own, so it is routed to the same two places and nowhere else: a
// paste over the card is not a run of answering letters.
func (m *model) paste(text string) (tea.Model, tea.Cmd) {
	switch m.mode {
	case modeUnlock:
		if !m.unlocking {
			m.typed = append(m.typed, []rune(text)...)
		}
	case modeFiles:
		if item := m.current(); item != nil {
			item.picker.filter = append(item.picker.filter, []rune(text)...)
			item.picker.at = 0
		}
	case modeRules:
		if e := m.editor; e != nil && e.form != nil && e.form.input != nil {
			updated, cmd := e.form.input.Update(tea.PasteMsg{Content: text})
			e.form.input = &updated

			return m, cmd
		}
	case modeTools:
		if m.screen != nil {
			return m, m.toolsPaste(text)
		}
	case modeCard, modeGrant, modeHelp, modeDiff:
	}

	return m, nil
}

// present puts a request on the pile. A request already here is redrawn rather
// than duplicated: the daemon re-raising one is a stream that reconnected, not
// a second question.
func (m *model) present(msg presentMsg) {
	for _, existing := range m.queue {
		if existing.id != msg.id {
			continue
		}

		existing.view = msg.view
		existing.width = 0

		return
	}

	m.queue = append(m.queue, &card{
		id:      msg.id,
		since:   waitingSince(msg),
		view:    msg.view,
		reading: -1,
		grant:   grantForm{seconds: 3600},
	})

	// A new card does not steal the screen from one somebody is reading. It
	// goes on the end and the header says how many are waiting, which is what
	// the window does with its popup queue (decision AA).
	if len(m.queue) == 1 {
		m.sel = 0
	}

	m.liftCardArrived(msg.id, msg.view.Kind)
	m.armFront()
}

// waitingSince is when the request started waiting, and not when this screen
// first saw it.
//
// The two used to be the same thing and are not since a terminal can join a
// request that was raised before it started (decision AL): a card that had been
// on somebody's desktop for forty minutes would say "waiting 0s" here, which is
// the one number on the header that somebody uses to decide whether to hurry.
// The request's own timestamp is what the daemon put on it; the fall-back is
// when it reached this screen, for a host that sent none.
func waitingSince(msg presentMsg) time.Time {
	if msg.view.CreatedAt == "" {
		return msg.since
	}

	created, err := time.Parse(time.RFC3339, msg.view.CreatedAt)
	if err != nil {
		return msg.since
	}

	return created
}

// dismiss takes a card away because the daemon said so, whatever the reason:
// this terminal answered it, another approver did, the requester gave up, or
// the budget ran out.
func (m *model) dismiss(id string) {
	for i, existing := range m.queue {
		if existing.id != id {
			continue
		}

		if !m.answered[id] {
			m.say(existing.view.Title + " was settled without this terminal.")
		}

		delete(m.answered, id)

		m.queue = append(m.queue[:i], m.queue[i+1:]...)

		if m.sel >= len(m.queue) {
			m.sel = max(0, len(m.queue)-1)
		}

		if m.editor != nil && m.editor.request == id {
			// The rules are still worth editing without the request they
			// were opened over; only the check against it goes.
			m.editor.request = ""
			m.editor.subject = ""
			m.editor.matched = nil
			m.editor.proposed = nil
		}

		if m.mode != modeCard && m.mode != modeHelp && m.mode != modeRules && m.mode != modeTools {
			m.mode = modeCard
		}

		return
	}
}

// settled reports what happened to an answer this terminal sent.
//
// A failure leaves the card exactly where it was, because the request is still
// waiting: the usual reason is that somebody else answered first, and the
// second-usual is that the daemon went away, and neither is a reason to stop
// showing a question that has not been settled.
func (m *model) settled(msg answeredMsg) tea.Cmd {
	item := m.card(msg.id)

	if msg.err == nil {
		// The dismissal is what takes the card off, and it is on its way.
		return nil
	}

	delete(m.answered, msg.id)

	if item == nil {
		return nil
	}

	item.answering = false
	item.note = "The answer did not go through: " + msg.err.Error()
	item.noteErr = true

	return nil
}

func (m *model) replaceDiff(msg diffMsg) {
	item := m.card(msg.id)
	if item == nil {
		return
	}

	item.answering = false

	if msg.err != nil {
		item.note = "The rest of the diff could not be fetched: " + msg.err.Error()
		item.noteErr = true

		return
	}

	if item.view.Git == nil {
		return
	}

	diff := msg.diff
	item.view.Git.Diff = &diff
	item.width = 0
	item.note = ""

	// The file being read may not be the same file, or may not exist, in a diff
	// that arrived whole.
	if item.reading >= len(diff.Files) {
		item.reading = -1
		m.mode = modeCard
	}

	if diff.Truncated {
		item.note = "Even the whole diff was too large to send in one piece."
		item.noteErr = false
	}
}

// diffOf is the change a request carries, or nothing, without every caller
// having to walk two pointers to find out which.
func diffOf(view bridge.RequestView) *bridge.DiffView {
	if view.Git == nil {
		return nil
	}

	return view.Git.Diff
}

func (m *model) card(id string) *card {
	for _, item := range m.queue {
		if item.id == id {
			return item
		}
	}

	return nil
}

// stated is a read of the store's state and the settings. While the stream
// is up it says both, and a read that set out before a seal must not open the
// screen again, so it is dropped.
func (m *model) stated(msg stateMsg) {
	if m.observing {
		return
	}

	if msg.settings != nil {
		m.settings = msg.settings
	}

	if msg.lock != nil {
		m.lock = msg.lock
	}
}

// lockWord and lockReason are the store's state as this screen needs it: the
// word every surface uses, or nothing at all when the daemon has not been
// asked yet. Not-asked is not the same as "unknown" and must not draw as a
// fault.
func (m *model) lockWord() string {
	if m.lock == nil {
		return ""
	}

	return m.lock.State
}

func (m *model) lockReason() string {
	if m.lock == nil {
		return ""
	}

	return m.lock.Reason
}

func (m *model) current() *card {
	if m.sel < 0 || m.sel >= len(m.queue) {
		return nil
	}

	return m.queue[m.sel]
}

func (m *model) say(text string) {
	m.status = text
	m.statusErr = false
}

func (m *model) complain(text string) {
	m.status = text
	m.statusErr = true
}

// key is every keystroke this program understands, and the three modes are the
// three questions it can be asking.
func (m *model) key(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Ctrl-C leaves whatever is on screen, always. A prompt that could trap
	// somebody in it would be a prompt they answer to get out of, and an answer
	// given to escape a program is not an answer.
	if key == "ctrl+c" {
		return m, tea.Quit
	}

	if m.mode == modeHelp {
		switch key {
		case "up", "k":
			m.helpScroll--
		case "down", "j":
			m.helpScroll++
		case "pgup", "b":
			m.helpScroll -= m.bodyHeight()
		case "pgdown", " ":
			m.helpScroll += m.bodyHeight()
		default:
			m.mode = m.helpFrom
		}

		return m, nil
	}

	if m.mode == modeUnlock {
		return m.unlockKey(msg, key)
	}

	if m.mode == modeFiles {
		return m.filesKey(msg, key)
	}

	if m.mode == modeDiff {
		return m.diffKey(key)
	}

	if m.mode == modeGrant {
		return m.grantKey(key)
	}

	if m.mode == modeRules && m.editor != nil {
		return m.rulesKey(msg, key)
	}

	if m.mode == modeTools && m.screen != nil {
		return m.toolsKey(msg, key)
	}

	return m.cardKey(key)
}

// canUnlock reports whether there is a store here to open. "Not created yet" is
// not one of them: there is nothing to unlock, and `ladulas init` is the answer
// rather than a passphrase field (§14).
func (m *model) canUnlock() bool {
	switch m.lockWord() {
	case bridge.StateSealed, bridge.StateLocked:
		return m.attached
	default:
		return false
	}
}

// unlockKey is the passphrase field. It is a field and not a form: there is one
// thing to type and two ways out of it.
func (m *model) unlockKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	if m.unlocking {
		// The daemon is checking it. Ignoring keys here is deliberate: the one
		// worth catching is a second enter, which would send the passphrase
		// twice and spend two of whatever attempts the store allows.
		return m, nil
	}

	switch key {
	case "esc":
		m.clearTyped()
		m.mode = modeCard

		return m, nil

	case "enter":
		return m, m.submitPassphrase()

	case "backspace":
		if len(m.typed) > 0 {
			m.typed[len(m.typed)-1] = 0
			m.typed = m.typed[:len(m.typed)-1]
		}

		return m, nil

	case "ctrl+u":
		m.clearTyped()

		return m, nil
	}

	// Everything else that is a character somebody typed. A key with a name —
	// "up", "f2" — carries no text, and typing one into a passphrase would put
	// its name in the passphrase.
	m.typed = append(m.typed, []rune(msg.Text)...)

	return m, nil
}

// clearTyped zeroes what was typed rather than dropping the slice, so the
// characters do not sit in a heap this process may still dump (§16).
func (m *model) clearTyped() {
	for i := range m.typed {
		m.typed[i] = 0
	}

	m.typed = m.typed[:0]
}

// submitPassphrase sends what was typed and clears it here.
//
// An empty passphrase is not refused: on an instance that enrolled "unlock at
// login" it is the whole of the answer, and the daemon is the one that knows
// whether it is (decision I).
func (m *model) submitPassphrase() tea.Cmd {
	passphrase := []byte(string(m.typed))

	m.clearTyped()
	m.unlocking = true
	m.status = ""

	return func() tea.Msg {
		view, err := m.api.Unlock(passphrase)

		wipe(passphrase)

		return unlockedMsg{lock: view, err: err}
	}
}

// unlocked is what the daemon said about the passphrase.
func (m *model) unlocked(msg unlockedMsg) {
	m.unlocking = false

	if msg.err != nil {
		// The daemon's own sentence, which distinguishes a wrong passphrase
		// from a store that could not be opened at all.
		m.complain(msg.err.Error())

		return
	}

	// The stream says the store opened as well, and while it is up it is
	// the one that says so; without it the answer is all there is.
	if !m.observing {
		view := msg.lock
		m.lock = &view
	}

	m.mode = modeCard

	m.say("The store is open. Requests raised here come to this terminal.")
}

//nolint:cyclop // a key table is a list of cases; splitting it hides the table.
func (m *model) cardKey(key string) (tea.Model, tea.Cmd) {
	if key != "q" {
		m.quitConfirm = false
	}

	item := m.current()

	switch key {
	case "q":
		// Leaving with something waiting takes this approver away, and the
		// request goes on waiting for whoever else can answer it. That is
		// ordinary and is not a denial — but it is worth one keystroke of
		// confirmation, because the person who quits is often the one the
		// request was waiting for.
		if len(m.queue) > 0 && !m.quitConfirm {
			m.quitConfirm = true
			m.complain(fmt.Sprintf(
				"%s still waiting. Press q again to leave %s to the other approvers.",
				plural(int32(len(m.queue)), "request is", "requests are"),
				pronoun(len(m.queue))))

			return m, nil
		}

		return m, tea.Quit

	case "?":
		m.openHelp()

		return m, nil

	case "e":
		return m, m.openRules()

	case "t":
		return m, m.openTools()

	case "T":
		return m, m.takeExecution()

	case "u":
		// Unlocking is only offered where there is something to unlock, and
		// only from the empty screen: a sealed store raises no cards, so there
		// is never one under this.
		if m.canUnlock() && item == nil {
			m.mode = modeUnlock
			m.clearTyped()
			m.status = ""
		}

		return m, nil

	// Moving between waiting requests is `[` and `]`, and a number picks one
	// straight off the strip. It had the arrow keys and tab, which are the keys
	// somebody reaches for to move around the diff in front of them — so on
	// the ordinary card, with one request waiting, every arrow key appeared to
	// do nothing at all. Choosing between requests is the rarer need and gets
	// the rarer keys.
	case "]":
		if len(m.queue) > 1 {
			m.sel = (m.sel + 1) % len(m.queue)
		}

		return m, nil

	case "[":
		if len(m.queue) > 1 {
			m.sel = (m.sel - 1 + len(m.queue)) % len(m.queue)
		}

		return m, nil
	}

	if index := strings.IndexByte("123456789", key[0]); len(key) == 1 &&
		index >= 0 && index < len(m.queue) {
		m.sel = index

		return m, nil
	}

	if item == nil {
		return m, nil
	}

	return m.itemKey(item, key)
}

// itemKey is the card: the facts, and the answers.
//
// Nothing here moves a cursor. Every key either scrolls the card, opens
// something, or answers — which is what makes `enter` usable for the answer
// somebody gives most often. Reading a file is a screen of its own, and `enter`
// there closes it (decision AN).
//
//nolint:cyclop // a key table is a list of cases; splitting it hides the table.
func (m *model) itemKey(item *card, key string) (tea.Model, tea.Cmd) {
	// Drawn before it is moved, because `G` means "the end" and the end is not
	// known until the card has been laid out at this width. Pressed before the
	// first paint it used to scroll to line zero of nothing.
	m.rebuild(item)

	switch key {
	case "up", "k":
		item.scroll--
	case "down", "j":
		item.scroll++
	case "pgup", "b":
		item.scroll -= m.bodyHeight()
	case "pgdown", " ":
		item.scroll += m.bodyHeight()
	case "home", "g":
		item.scroll = 0
	case "end", "G":
		item.scroll = len(item.lines)
	case "f":
		m.openFiles(item)
	case "n":
		m.stepFile(item, 1)
	case "p":
		m.stepFile(item, -1)
	case "r":
		return m, m.fetchDiff(item)
	// Enter is approve, the way it is the default action in a dialog: the
	// answer given most often should be the key under the reader's hand. It
	// means this only here — on the screen whose whole content is the four facts
	// a decision rests on. In the change itself it closes the change.
	case "enter", "a":
		if !m.mayApprove(item, key) {
			return m, nil
		}

		return m, m.answer(item, bridge.AnswerBody{Decision: "approve"})
	case "d":
		return m, m.answer(item, bridge.AnswerBody{Decision: "deny"})
	case "w":
		m.openGrant(item)
	case "A":
		return m, m.allowAlways(item)
	}

	return m, nil
}

// Arming (decision BT), as a terminal can have it.
//
// The window's rule is that Enter answers only on a key going down after the
// default has armed, so that a key held from before the card appeared never
// counts. A terminal has no key going up: Bubble Tea is told of presses, and
// an auto-repeat looks like a press unless the terminal speaks the kitty
// keyboard protocol and flags it. So here an approving key is ignored while
// the card arms, a key the terminal flags as a repeat is ignored always, and
// an approving key that comes within heldGap of one that was ignored is taken
// for the same key still held down and ignored too. The cost is that a second,
// deliberate press made within heldGap of an early one is ignored as well;
// the bar and the status line say why, and the next press works.
//
// `a` is held to the same rule as enter: a stray letter typed into the wrong
// window approves as surely as a stray enter. A pairing is never approved by
// enter at all.

// heldGap is how close an approving key may follow an ignored one and still
// be taken for the same key held down: longer than a keyboard's repeat delay,
// which is 500 to 660 ms on the common defaults.
const heldGap = 700 * time.Millisecond

// armFrame is how often the arming bar is redrawn while it fills.
const armFrame = 90 * time.Millisecond

// armCells is how many cells the arming bar has.
const armCells = 5

// clockNow is the time by the arming clock.
func (m *model) clockNow() time.Time {
	if m.clock != nil {
		return m.clock()
	}

	return time.Now()
}

// armFront starts arming the card in front, if it came to the front since
// arming last started.
func (m *model) armFront() {
	item := m.current()
	if item == nil {
		m.front = ""

		return
	}

	if item.arm != nil && m.front == item.id {
		return
	}

	item.arm = desktop.NewArm(desktop.ArmTimeOf(item.view), m.clockNow())
	m.front = item.id
}

// armTick is the next redraw of the arming bar, while the card in front is
// still arming and none is on its way.
func (m *model) armTick() tea.Cmd {
	item := m.current()
	if item == nil || item.arm == nil || item.arm.Armed(m.clockNow()) || m.armTicking {
		return nil
	}

	m.armTicking = true

	return tea.Tick(armFrame, func(time.Time) tea.Msg {
		return armTickMsg{}
	})
}

// mayApprove says an approving key may answer the card now, and says why
// not when it may not.
func (m *model) mayApprove(item *card, key string) bool {
	if key == "enter" && item.view.Kind == "pairing" {
		item.note = "Pairing takes a, never enter."
		item.noteErr = false

		return false
	}

	now := m.clockNow()

	if item.arm == nil {
		m.armFront()
	}

	held := !item.early.IsZero() && now.Sub(item.early) < heldGap

	if item.arm == nil || !item.arm.Armed(now) || m.repeat || held {
		item.early = now
		item.note = "Approving works once the bar fills."
		item.noteErr = false

		if item.arm != nil && item.arm.Span() >= desktop.ArmTimeWarned {
			item.note = "With a warning, approving waits longer."
		}

		return false
	}

	return true
}

// armBar is the arming bar at a progress: "▰▰▰▱▱".
func armBar(progress float64) string {
	filled := min(int(progress*armCells), armCells)

	return strings.Repeat("▰", filled) + strings.Repeat("▱", armCells-filled)
}

// ruleWriter is what the terminal needs of the tool rules; the front end is
// one.
type ruleWriter interface {
	ToolRules(requestID string, candidate *frontend.ToolRule) (frontend.ToolRules, error)
	SaveToolRule(rule frontend.ToolRule) (frontend.ToolRules, error)
	DeleteToolRule(id string) (frontend.ToolRules, error)
	SetReadOnlyAutoApprove(enabled bool) (frontend.ToolRules, error)
}

// allowAlways is `A` on a tool request (decision BC): the first press shows
// the rule proposed from the request, generalised the way docat's `a`
// generalised it, and the second saves it and approves the request. Two
// presses because a rule answers every request like this one from then on,
// with nobody asked, and that is worth reading before it is made. A rule
// with a different shape is written in the desktop application's sheet.
func (m *model) allowAlways(item *card) tea.Cmd {
	if !isToolKind(item.view.Kind) || m.rules == nil || item.answering {
		return nil
	}

	id := item.id

	if item.proposed == nil {
		return func() tea.Msg {
			rules, err := m.rules.ToolRules(id, nil)

			return ruleMsg{id: id, rules: rules, err: err}
		}
	}

	rule := *item.proposed

	return func() tea.Msg {
		rules, err := m.rules.SaveToolRule(rule)

		return ruleMsg{id: id, rules: rules, saved: true, err: err}
	}
}

func (m *model) ruled(msg ruleMsg) tea.Cmd {
	item := m.card(msg.id)
	if item == nil {
		return nil
	}

	if msg.err != nil {
		item.proposed = nil
		item.note = sentenceOf(msg.err.Error())
		item.noteErr = true

		return nil
	}

	if !msg.saved {
		if msg.rules.Proposed == nil {
			item.note = "No rule could be proposed for this request."
			item.noteErr = true

			return nil
		}

		item.proposed = msg.rules.Proposed
		item.note = fmt.Sprintf("Press A again to save rule %s, allowing %s from now on "+
			"while somebody is at this machine, and approve this request.",
			item.proposed.ID, item.proposed.Match)
		item.noteErr = false

		return nil
	}

	name := item.proposed.ID
	item.proposed = nil
	m.say("Rule " + name + " saved.")

	return m.answer(item, bridge.AnswerBody{Decision: "approve"})
}

func isToolKind(kind string) bool {
	return kind == "tool-use" || kind == "secret-resolution"
}

func sentenceOf(text string) string {
	if text == "" {
		return text
	}

	return strings.ToUpper(text[:1]) + text[1:] + "."
}

// diffKey is one file's change on screen: somewhere to read, and one key to
// leave by.
//
// The answering letters still work, because they are deliberate and having to
// come back to say no to something you have just read would be its own small
// insult. `enter` does not: it is the key a reader presses without deciding to,
// and a signature is not something to approve by reflex.
func (m *model) diffKey(key string) (tea.Model, tea.Cmd) {
	item := m.current()
	if item == nil {
		m.mode = modeCard

		return m, nil
	}

	switch key {
	case "enter", "esc", "q":
		item.reading = -1
		m.mode = modeCard

		return m, nil

	case "up", "k":
		item.diffScroll--
	case "down", "j":
		item.diffScroll++
	case "pgup", "b":
		item.diffScroll -= m.bodyHeight()
	case "pgdown", " ":
		item.diffScroll += m.bodyHeight()
	case "home", "g":
		item.diffScroll = 0
	case "end", "G":
		item.diffScroll = len(m.diffLines(item))
	case "f":
		m.openFiles(item)
	case "n":
		m.stepFile(item, 1)
	case "p":
		m.stepFile(item, -1)
	case "r":
		return m, m.fetchDiff(item)
	case "a":
		// Not offered on a grant request, and refused by the daemon if it were
		// sent — so it is answered here, where the reason can be a sentence
		// rather than an error from the socket (decision AO).
		if item.view.GrantOnly {
			item.note = "This asks for a promise, not a signature. " +
				"Press w to say how long, or d to deny."
			item.noteErr = false

			return m, nil
		}

		return m, m.answer(item, bridge.AnswerBody{Decision: "approve"})
	case "d":
		return m, m.answer(item, bridge.AnswerBody{Decision: "deny"})
	case "w":
		m.openGrant(item)
	case "?":
		m.openHelp()
	}

	return m, nil
}

// openHelp puts the key table up. It closes back onto the Tools pages when
// it was opened from them, and onto the card otherwise — from a change too,
// which is where it always went.
func (m *model) openHelp() {
	m.helpFrom = modeCard
	if m.mode == modeTools {
		m.helpFrom = modeTools
	}

	m.mode = modeHelp
	m.helpScroll = 0
}

// openFiles puts the file list up, starting on the file somebody was last
// taken to.
func (m *model) openFiles(item *card) {
	if m.files(item) == 0 {
		item.note = "This request carries no diff to pick a file from."
		item.noteErr = false

		return
	}

	item.picker = filePicker{at: max(item.reading, 0)}
	m.mode = modeFiles
}

// filesKey drives the file list: a cursor, a filter, and one way in and out.
//
// Typing narrows rather than jumping to a letter, because the change this is for
// is a commit touching thirty files. That makes every printable key a filter
// key, which is why `esc` is the only way out: a `q` would otherwise be
// ambiguous between quitting and looking for `queue.go`.
func (m *model) filesKey(msg tea.KeyPressMsg, key string) (tea.Model, tea.Cmd) {
	item := m.current()
	if item == nil {
		m.mode = modeCard

		return m, nil
	}

	shown := m.shownFiles(item)
	picker := &item.picker

	switch key {
	case "esc":
		m.mode = modeCard

		return m, nil

	case "enter":
		m.mode = modeCard

		if picker.at < len(shown) {
			m.showFile(item, shown[picker.at].index)
		}

		return m, nil

	case "up", "k":
		picker.at--
	case "down", "j":
		picker.at++
	case "pgup":
		picker.at -= m.bodyHeight()
	case "pgdown":
		picker.at += m.bodyHeight()
	case "home":
		picker.at = 0
	case "end":
		picker.at = len(shown) - 1

	case "backspace":
		if len(picker.filter) > 0 {
			picker.filter = picker.filter[:len(picker.filter)-1]
			picker.at = 0
		}
	case "ctrl+u":
		picker.filter = picker.filter[:0]
		picker.at = 0

	default:
		if msg.Text != "" {
			picker.filter = append(picker.filter, []rune(msg.Text)...)
			picker.at = 0
		}
	}

	picker.at = min(max(picker.at, 0), max(len(m.shownFiles(item))-1, 0))

	return m, nil
}

// pickedFile is one row of the list: the file, and where it is in the diff so
// that choosing it can open the right one however the list was narrowed.
type pickedFile struct {
	index int
	file  bridge.DiffFileView
}

// shownFiles is the list as the filter leaves it. A filter matching nothing
// shows nothing, which is the honest answer and says itself.
func (m *model) shownFiles(item *card) []pickedFile {
	diff := diffOf(item.view)
	if diff == nil {
		return nil
	}

	needle := strings.ToLower(string(item.picker.filter))

	out := make([]pickedFile, 0, len(diff.Files))

	for index, file := range diff.Files {
		if needle != "" &&
			!strings.Contains(strings.ToLower(pathOf(file)), needle) {
			continue
		}

		out = append(out, pickedFile{index: index, file: file})
	}

	return out
}

// showFile puts one file's change on screen.
func (m *model) showFile(item *card, index int) {
	if index < 0 || index >= m.files(item) {
		return
	}

	if item.reading != index {
		item.diffScroll = 0
	}

	item.reading = index
	m.mode = modeDiff
}

// stepFile is the quick way through a change: the next file, straight to its
// diff, without the list in between. Reading a commit file by file is a motion
// rather than a choice, and it wraps, so `n` from the last file is the first.
func (m *model) stepFile(item *card, by int) {
	count := m.files(item)
	if count == 0 {
		item.note = "This request carries no diff to read."
		item.noteErr = false

		return
	}

	next := item.reading + by

	switch {
	case item.reading < 0 && by > 0:
		next = 0
	case item.reading < 0:
		next = count - 1
	case next < 0:
		next = count - 1
	case next >= count:
		next = 0
	}

	m.showFile(item, next)
}

// diffLines is the file being read, drawn. Like the card it is cached against
// the width it was drawn at, since that is the only thing that changes it.
func (m *model) diffLines(item *card) []string {
	diff := diffOf(item.view)
	if diff == nil || item.reading < 0 || item.reading >= len(diff.Files) {
		return nil
	}

	return renderFileDiff(m.st, diff.Files[item.reading], m.cardWidth())
}

// openGrant starts the "approve for a while" form, unless this request may not
// be promised for at all — a pairing, and a key listing, are answered once and
// there is nothing to make a promise about (§9).
func (m *model) openGrant(item *card) {
	offer := item.view.Grant
	if offer == nil {
		item.note = "This request cannot be approved for a while."
		item.noteErr = false

		return
	}

	item.grant = grantForm{
		field:   0,
		machine: offer.Session == "",
		seconds: min(3600, offer.MaxSeconds),
		place:   bridge.DefaultPlace(offer.Places),
	}

	m.mode = modeGrant
}

//nolint:cyclop // as above: this is the table for the grant form.
func (m *model) grantKey(key string) (tea.Model, tea.Cmd) {
	item := m.current()
	if item == nil {
		m.mode = modeCard

		return m, nil
	}

	offer := item.view.Grant
	if offer == nil {
		m.mode = modeCard

		return m, nil
	}

	form := &item.grant

	switch key {
	case "esc", "q", "w":
		m.mode = modeCard

		return m, nil

	case "tab", "down":
		form.field = (form.field + 1) % form.fields(offer)

		return m, nil

	case "up":
		form.field = (form.field + form.fields(offer) - 1) % form.fields(offer)

		return m, nil

	case "enter":
		m.mode = modeCard

		scope := "session"
		if form.machine {
			scope = "machine"
		}

		body := bridge.AnswerBody{
			Decision:     "approve",
			GrantSeconds: form.seconds,
			GrantScope:   scope,
		}

		if len(offer.Places) > 1 {
			body.GrantPlace = offer.Places[form.place].ID
		}

		return m, m.answer(item, body)
	}

	if form.field == 2 {
		switch key {
		case "left", "h":
			form.place = (form.place + len(offer.Places) - 1) % len(offer.Places)
		case "right", "l":
			form.place = (form.place + 1) % len(offer.Places)
		}

		return m, nil
	}

	if form.field == 0 {
		// With no session to name there is only one reach on offer, and the
		// form says so rather than letting the arrow keys pretend otherwise.
		if offer.Session != "" && (key == "left" || key == "right" ||
			key == "h" || key == "l") {
			form.machine = !form.machine
		}

		return m, nil
	}

	m.adjust(form, offer, key)

	return m, nil
}

// adjust moves the length. Quarter-hours on the arrows and hours on the shifted
// ones, because a promise is a round number somebody chose and not a value to
// be dialled in a minute at a time.
func (m *model) adjust(form *grantForm, offer *bridge.GrantOffer, key string) {
	const (
		quarter = int64(15 * 60)
		hour    = int64(60 * 60)
	)

	switch key {
	case "left", "h":
		form.seconds -= quarter
	case "right", "l":
		form.seconds += quarter
	case "H":
		form.seconds -= hour
	case "L":
		form.seconds += hour
	default:
		index := strings.IndexByte("123456789", key[0])
		if len(key) != 1 || index < 0 || index >= len(offer.Suggestions) {
			return
		}

		form.seconds = offer.Suggestions[index]
	}

	form.seconds = min(max(form.seconds, minGrantSeconds), offer.MaxSeconds)
}

// minGrantSeconds is the shortest promise the bridge will make, and is here so
// that the form refuses to dial below it rather than offering a length that is
// then rejected.
const minGrantSeconds = 60

// answer sends a decision. The card stays where it is until the daemon takes it
// away, which is what makes an answer that lost a race visible.
func (m *model) answer(item *card, body bridge.AnswerBody) tea.Cmd {
	if item.answering {
		return nil
	}

	item.answering = true
	item.note = ""
	m.answered[item.id] = true

	id := item.id

	return func() tea.Msg {
		err := m.api.Answer(id, body)

		return answeredMsg{
			id:       id,
			approved: body.Decision == "approve",
			err:      err,
		}
	}
}

// fetchDiff asks the machine that wants the signature for the rest of a diff
// the caps cut short (§5).
func (m *model) fetchDiff(item *card) tea.Cmd {
	diff := diffOf(item.view)
	if diff == nil || !diff.Truncated {
		item.note = "The whole diff is already here."
		item.noteErr = false

		return nil
	}

	if item.answering {
		return nil
	}

	item.answering = true
	item.note = "Asking for the rest of the diff…"
	item.noteErr = false

	id := item.id

	return func() tea.Msg {
		view, err := m.api.Diff(id, bridge.DiffBody{})

		return diffMsg{id: id, diff: view, err: err}
	}
}

// files is how many files the change touches, for the footer that offers to
// list them. Zero when there is no diff, which is when there is nothing to
// pick from.
func (m *model) files(item *card) int {
	if diff := diffOf(item.view); diff != nil {
		return len(diff.Files)
	}

	return 0
}

// rebuild redraws the card when the width has changed, which is the only thing
// that changes it now that the diff is not folded into it.
func (m *model) rebuild(item *card) {
	width := m.cardWidth()

	if item.width == width && item.lines != nil {
		return
	}

	item.lines = renderCard(m.st, item.view, width)
	item.width = width
}

func (m *model) cardWidth() int {
	return max(m.width-2, 20)
}

func pronoun(n int) string {
	if n == 1 {
		return "it"
	}

	return "them"
}

// clamp keeps the scroll inside the card, and is applied at draw time rather
// than at every keystroke so that a page down at the bottom is not an error.
func clamp(scroll, rows, height int) int {
	if rows <= height {
		return 0
	}

	return min(max(scroll, 0), rows-height)
}

// truncate cuts a line to the width, for the header and the queue strip where
// what is cut is a name rather than a fact somebody is deciding on.
func truncate(text string, width int) string {
	if width <= 0 {
		return ""
	}

	return ansi.Truncate(text, width, "…")
}

// executionTaker is what `T` needs; the front end is one.
type executionTaker interface {
	TakeExecution(claim bool) (told, unreachable []string, err error)
}

// tookMsg is what the agent machines said to `T`.
type tookMsg struct {
	told, unreachable []string
	err               error
}

// takeExecution is `T`, docat's take-over: the agent machines that ask this
// one run and resolve here from now on, whichever trusted machine somebody is
// at (decision BE). It is a pin rather than a toggle, and `ladulas holders
// release` hands the choice back to presence.
func (m *model) takeExecution() tea.Cmd {
	if m.taker == nil {
		return nil
	}

	m.say("Telling the agent machines that this one runs their requests…")

	return func() tea.Msg {
		told, unreachable, err := m.taker.TakeExecution(true)

		return tookMsg{told: told, unreachable: unreachable, err: err}
	}
}

func (m *model) took(msg tookMsg) {
	switch {
	case msg.err != nil:
		m.complain(sentenceOf(msg.err.Error()))
	case len(msg.told) == 0 && len(msg.unreachable) == 0:
		m.complain("No agent machine asks this one.")
	case len(msg.unreachable) > 0:
		m.complain("Runs here now for " + listOr(msg.told, "none") +
			"; could not reach " + strings.Join(msg.unreachable, ", ") + ".")
	default:
		m.say("Agent machines' requests run here now: " + strings.Join(msg.told, ", ") + ".")
	}
}

func listOr(names []string, none string) string {
	if len(names) == 0 {
		return none
	}

	return strings.Join(names, ", ")
}
