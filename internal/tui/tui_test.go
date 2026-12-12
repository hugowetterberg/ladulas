package tui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// What the terminal has to get right.
//
// It is a surface for answering signing requests, so the things worth asserting
// are the things that would make somebody approve the wrong thing or fail to
// refuse the right one: that the card says what the request is, that the diff
// is there to be read, that the answer keys are on screen whatever is scrolled
// where, and that what goes back to the instance is what was pressed.

// stub is the bridge as this program sees it: a handler that answers the three
// calls the terminal makes, and remembers what it was told.
type stub struct {
	mu sync.Mutex

	view    bridge.RequestView
	answers []bridge.AnswerBody
	refuse  string
	full    bridge.DiffView
	lock    string
	// wrong is the daemon's refusal, when the passphrase is not the one.
	wrong       string
	passphrases []string
}

func (s *stub) typed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]string(nil), s.passphrases...)
}

func (s *stub) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/requests/{id}", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		s.mu.Lock()
		defer s.mu.Unlock()

		_ = json.NewEncoder(w).Encode(s.view)
	})

	mux.HandleFunc("POST /api/v1/requests/{id}/answer", func(
		w http.ResponseWriter, r *http.Request,
	) {
		var body bridge.AnswerBody

		_ = json.NewDecoder(r.Body).Decode(&body)

		s.mu.Lock()
		defer s.mu.Unlock()

		s.answers = append(s.answers, body)

		if s.refuse != "" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": s.refuse})

			return
		}

		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	mux.HandleFunc("POST /api/v1/requests/{id}/diff", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		s.mu.Lock()
		defer s.mu.Unlock()

		_ = json.NewEncoder(w).Encode(s.full)
	})

	mux.HandleFunc("POST /api/v1/lock/unlock", func(
		w http.ResponseWriter, r *http.Request,
	) {
		var body struct {
			Passphrase []byte `json:"passphrase"`
		}

		_ = json.NewDecoder(r.Body).Decode(&body)

		s.mu.Lock()
		s.passphrases = append(s.passphrases, string(body.Passphrase))
		wrong := s.wrong
		s.mu.Unlock()

		if wrong != "" {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": wrong})

			return
		}

		s.mu.Lock()
		s.lock = bridge.StateUnlocked
		s.mu.Unlock()

		_ = json.NewEncoder(w).Encode(bridge.LockView{State: bridge.StateUnlocked})
	})

	mux.HandleFunc("GET /api/v1/lock", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		s.mu.Lock()
		state := s.lock
		s.mu.Unlock()

		if state == "" {
			state = bridge.StateUnlocked
		}

		_ = json.NewEncoder(w).Encode(bridge.LockView{State: state})
	})

	mux.HandleFunc("GET /api/v1/settings", func(
		w http.ResponseWriter, _ *http.Request,
	) {
		_ = json.NewEncoder(w).Encode(bridge.SettingsView{
			SignTimeoutSeconds:        3600,
			DefaultSignTimeoutSeconds: 3600,
			MinSignTimeoutSeconds:     30,
			MaxSignTimeoutSeconds:     86400,
		})
	})

	return mux
}

func (s *stub) sent() []bridge.AnswerBody {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]bridge.AnswerBody(nil), s.answers...)
}

// gitView is an ordinary commit signature: the thing this program exists for.
func gitView() bridge.RequestView {
	return bridge.RequestView{
		ID:      "req-1",
		Kind:    "git-sign",
		Title:   "Git signature",
		Subject: "a listener that binds one tier",
		Key: &bridge.KeyView{
			Label:       "work",
			Fingerprint: "SHA256:workkey",
			Algorithm:   "ssh-ed25519",
		},
		Requester: &bridge.RequesterView{
			Local:   true,
			Program: "/usr/bin/git",
			Asker:   "this kitty window",
			Chain:   "git ← zsh ← kitty",
		},
		Grant: &bridge.GrantOffer{
			Session:     "this kitty window",
			Machine:     "guppy",
			MaxSeconds:  8 * 3600,
			Suggestions: []int64{900, 3600, 3 * 3600, 8 * 3600},
		},
		Git: &bridge.GitView{
			Verified:   true,
			ObjectType: "commit",
			Repository: "/home/hugo/Projects/ladulas",
			Branch:     "main",
			Subject:    "a listener that binds one tier",
			Message:    "a listener that binds one tier\n\nand an address that was our own.",
			Author: &bridge.IdentityView{
				Name:  "Hugo Wetterberg",
				Email: "hugo@example.com",
				Time:  "2026-09-01 09:12:00",
			},
			Diff: &bridge.DiffView{
				FilesChanged: 1,
				Insertions:   1,
				Deletions:    1,
				Truncated:    true,
				Files: []bridge.DiffFileView{{
					OldPath:    "agent/server.go",
					NewPath:    "agent/server.go",
					Status:     "modified",
					Insertions: 1,
					Deletions:  1,
					Hunks: []bridge.DiffHunkView{{
						Header: "@@ -150,3 +150,3 @@ func listen() {",
						Lines: []bridge.DiffLineView{
							{Kind: "context", Text: "\tlistener, err := net.Listen(...)"},
							{Kind: "removed", Text: "\tos.Chmod(path, 0o644)"},
							{Kind: "added", Text: "\tos.Chmod(path, 0o600)"},
						},
					}},
				}},
			},
		},
	}
}

// fixture is a model with a request already on screen, which is the state every
// one of these is about.
func fixture(t *testing.T) (*model, *stub) {
	t.Helper()

	host := &stub{view: gitView()}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")

	m.width = 100
	m.height = 40
	m.attached = true

	m.present(presentMsg{
		id:    "req-1",
		since: time.Now(),
		view:  host.view,
	})

	// Read for a minute, so that the card has armed (decision BT).
	later := time.Now().Add(time.Minute)
	m.clock = func() time.Time { return later }

	return m, host
}

// keystroke is one key as the program will read it. The names are the ones
// Key.String() produces, which is what the key tables in this package match on,
// so a test presses the key a person presses.
func keystroke(name string) tea.KeyPressMsg {
	named := map[string]rune{
		"enter":     tea.KeyEnter,
		"tab":       tea.KeyTab,
		"esc":       tea.KeyEscape,
		"up":        tea.KeyUp,
		"down":      tea.KeyDown,
		"left":      tea.KeyLeft,
		"right":     tea.KeyRight,
		"backspace": tea.KeyBackspace,
	}

	if code, ok := named[name]; ok {
		return tea.KeyPressMsg{Code: code}
	}

	if name == "shift+tab" {
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	}

	if after, ok := strings.CutPrefix(name, "ctrl+"); ok {
		return tea.KeyPressMsg{Code: rune(after[0]), Mod: tea.ModCtrl}
	}

	runes := []rune(name)
	if len(runes) != 1 {
		// A run of characters is typed one key at a time in v2; a test that
		// sends a word means each letter.
		panic("keystroke: not a single key: " + name)
	}

	return tea.KeyPressMsg{Code: runes[0], Text: name}
}

// press feeds a key and runs whatever command came back, so that a test sees
// what the program does rather than what it intends to do.
//
// A person reading the card is slower than arming (decision BT), so each key
// is pressed a minute after the card came up: a test about something else
// is not a test of arming. The arming tests press keys with Update and a
// clock of their own.
func press(t *testing.T, m *model, keys ...string) {
	t.Helper()

	for _, key := range keys {
		later := time.Now().Add(time.Minute)
		m.clock = func() time.Time { return later }

		_, cmd := m.Update(keystroke(key))

		run(m, cmd)
	}
}

// run carries out a command and whatever follows from it, the parts of a
// batch one after the other.
func run(m *model, cmd tea.Cmd) {
	for cmd != nil {
		msg := cmd()
		if msg == nil {
			return
		}

		// The arming bar's redraw is a timer that, on a clock standing
		// still, would never stop; there is nothing in it to run.
		if _, ok := msg.(armTickMsg); ok {
			return
		}

		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, each := range batch {
				run(m, each)
			}

			return
		}

		_, cmd = m.Update(msg)
	}
}

// TestTheCardSaysWhatIsBeingSigned: the four facts decision W says a card leads
// with — what is being asked, on what, by which program, with which key.
func TestTheCardSaysWhatIsBeingSigned(t *testing.T) {
	m, _ := fixture(t)

	screen := m.render()

	for _, want := range []string{
		"Git signature",
		"a listener that binds one tier",
		"/home/hugo/Projects/ladulas",
		"Hugo Wetterberg",
		"SHA256:workkey",
		"this kitty window",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("the card does not say %q", want)
		}
	}

	// The provenance line is what keeps the whole rich prompt honest (§5): it
	// says which half of the card is derived from the bytes being signed.
	if !strings.Contains(screen, "checked against the bytes") {
		t.Error("the card does not say what was checked against the payload")
	}
}

// TestTheAnswerKeysAreAlwaysOnScreen: buttons underneath the diff meant
// scrolling past the whole change before you could refuse it, which the window
// learned and wrote down. Whatever is scrolled where, the way to say no is in
// the same place.
func TestTheAnswerKeysAreAlwaysOnScreen(t *testing.T) {
	m, _ := fixture(t)

	press(t, m, "G")

	screen := m.render()

	if !strings.Contains(screen, "deny") {
		t.Error("scrolled to the bottom, there is no way to refuse on screen")
	}

	if !strings.Contains(screen, "approve once") {
		t.Error("scrolled to the bottom, there is no way to approve on screen")
	}
}

// twoFileView is a change touching two files, which is what a file list is for
// and what one file cannot test.
func twoFileView() bridge.RequestView {
	view := gitView()

	view.Git.Diff.FilesChanged = 2
	view.Git.Diff.Files = append(view.Git.Diff.Files, bridge.DiffFileView{
		OldPath:    "pkg/peer/collect.go",
		NewPath:    "pkg/peer/collect.go",
		Status:     "modified",
		Insertions: 1,
		Hunks: []bridge.DiffHunkView{{
			Header: "@@ -491,3 +491,4 @@ func collectedTimeout() {",
			Lines: []bridge.DiffLineView{
				{Kind: "added", Text: "\tconst maxCollectedTimeout = time.Hour"},
			},
		}},
	})

	return view
}

// twoFiles is a model with that change on screen.
func twoFiles(t *testing.T) (*model, *stub) {
	t.Helper()

	host := &stub{view: twoFileView()}
	m := newModel(frontend.NewAPI(host.handler()), "sock")

	m.width = 110
	m.height = 40
	m.attached = true

	m.present(presentMsg{id: "req-1", since: time.Now(), view: twoFileView()})

	return m, host
}

// TestTheCardListsTheFilesAndNotTheHunks: the diffstat and what was touched are
// what an approver reads first, and folding thirty files' worth of hunks into
// the card is what pushes the facts a decision rests on off the screen
// (decision AN).
func TestTheCardListsTheFilesAndNotTheHunks(t *testing.T) {
	m, _ := twoFiles(t)

	press(t, m, "G")

	screen := m.render()

	for _, want := range []string{
		"2 files changed",
		"agent/server.go",
		"pkg/peer/collect.go",
		"Press f to read one of them",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("the card does not say %q:\n%s", want, screen)
		}
	}

	if strings.Contains(screen, "os.Chmod(path, 0o600)") {
		t.Error("the card carries the hunks, which is what makes it unbounded")
	}
}

// TestTheFileListOpensOneFilesChange: `f`, choose, read. It replaced a cursor
// living in the card that could only be moved with keys nobody found — the
// arrows scrolled and `n` was in the help table and nowhere else, so the second
// file of a change could not be reached at all.
func TestTheFileListOpensOneFilesChange(t *testing.T) {
	m, _ := twoFiles(t)

	press(t, m, "f")

	if m.mode != modeFiles {
		t.Fatal("f did not open the file list")
	}

	press(t, m, "down", "enter")

	if m.mode != modeDiff {
		t.Fatal("choosing a file did not open its change")
	}

	if !strings.Contains(m.render(), "maxCollectedTimeout") {
		t.Errorf("the second file's change is not on screen:\n%s", m.render())
	}

	if !strings.Contains(m.render(), "file 2 of 2") {
		t.Errorf("the screen does not say which file this is:\n%s", m.render())
	}
}

// TestTypingNarrowsTheFileList: the change this is for is a commit touching
// thirty files, and the answer to "where is the one I care about" should be
// typing part of its name.
func TestTypingNarrowsTheFileList(t *testing.T) {
	m, _ := twoFiles(t)

	press(t, m, "f", "c", "o", "l", "l")

	screen := m.render()

	if strings.Contains(screen, "agent/server.go") {
		t.Errorf("the filter did not narrow the list:\n%s", screen)
	}

	if !strings.Contains(screen, "pkg/peer/collect.go") {
		t.Errorf("the filter hid the file it matches:\n%s", screen)
	}

	// And enter opens the file the filter left, not the one at that place in
	// the whole list.
	press(t, m, "enter")

	if !strings.Contains(m.render(), "maxCollectedTimeout") {
		t.Errorf("enter opened the wrong file:\n%s", m.render())
	}
}

// TestEscapeLeavesTheFileListAlone: every printable key narrows the list, so
// `esc` is the only way out — and it changes nothing.
func TestEscapeLeavesTheFileListAlone(t *testing.T) {
	m, _ := twoFiles(t)

	press(t, m, "f", "down", "esc")

	if m.mode != modeCard {
		t.Fatal("esc did not close the file list")
	}

	if m.current().reading != -1 {
		t.Error("esc opened a file anyway")
	}
}

// TestNStepsStraightToTheNextFile: reading a commit file by file is a motion
// rather than a choice, so it does not go through the list. And it wraps.
func TestNStepsStraightToTheNextFile(t *testing.T) {
	m, _ := twoFiles(t)

	press(t, m, "n")

	if m.mode != modeDiff || m.current().reading != 0 {
		t.Fatalf("n opened %d in mode %v", m.current().reading, m.mode)
	}

	press(t, m, "n")

	if m.current().reading != 1 {
		t.Errorf("a second n went to %d", m.current().reading)
	}

	press(t, m, "n")

	if m.current().reading != 0 {
		t.Errorf("n from the last file went to %d rather than wrapping",
			m.current().reading)
	}

	press(t, m, "p")

	if m.current().reading != 1 {
		t.Errorf("p from the first file went to %d", m.current().reading)
	}
}

// TestEnterApprovesOnTheCardAndClosesTheChange: the one that has to be right.
// Enter is the answer somebody gives most often and belongs under their hand —
// on the screen whose whole content is the facts a decision rests on. While
// somebody is scrolling through the change it closes the change, because a
// signature is not a thing to approve by reflex (decision AN).
func TestEnterApprovesOnTheCardAndClosesTheChange(t *testing.T) {
	m, host := twoFiles(t)

	press(t, m, "n")

	if m.mode != modeDiff {
		t.Fatal("n did not open a change to read")
	}

	press(t, m, "enter")

	if sent := host.sent(); len(sent) != 0 {
		t.Fatalf("enter in the change answered the request: %+v", sent)
	}

	if m.mode != modeCard {
		t.Error("enter in the change did not close it")
	}

	// Back on the card, it is the answer.
	press(t, m, "enter")

	sent := host.sent()
	if len(sent) != 1 || sent[0].Decision != "approve" {
		t.Fatalf("enter on the card sent %+v", sent)
	}
}

// TestTheChangeCanStillBeAnsweredByLetter: having to come back to the card to
// say no to something you have just read would be its own small insult. The
// letters are deliberate; enter is not.
func TestTheChangeCanStillBeAnsweredByLetter(t *testing.T) {
	m, host := twoFiles(t)

	press(t, m, "n", "d")

	sent := host.sent()
	if len(sent) != 1 || sent[0].Decision != "deny" {
		t.Fatalf("d in the change sent %+v", sent)
	}
}

// TestChoosingBetweenWaitingRequests: it moved off tab and the arrows, so the
// keys it moved to have to work — and a digit has to pick one straight off the
// strip.
func TestChoosingBetweenWaitingRequests(t *testing.T) {
	host := &stub{view: gitView()}
	m := newModel(frontend.NewAPI(host.handler()), "sock")

	m.width = 100
	m.height = 40
	m.attached = true

	first := gitView()
	first.Subject = "the first request"

	second := gitView()
	second.Subject = "the second request"

	m.present(presentMsg{id: "req-1", since: time.Now(), view: first})
	m.present(presentMsg{id: "req-2", since: time.Now(), view: second})

	press(t, m, "]")

	if got := m.current().id; got != "req-2" {
		t.Errorf("] selected %s", got)
	}

	press(t, m, "[")

	if got := m.current().id; got != "req-1" {
		t.Errorf("[ selected %s", got)
	}

	press(t, m, "2")

	if got := m.current().id; got != "req-2" {
		t.Errorf("2 selected %s", got)
	}

	// And an arrow key stays with the diff rather than changing the subject
	// under somebody who was reading it.
	press(t, m, "right")

	if got := m.current().id; got != "req-2" {
		t.Errorf("an arrow key changed the request to %s", got)
	}
}

// TestApprovingOnceSendsAnApprovalAndNoPromise: the ordinary answer, and the
// one it must not quietly become.
func TestApprovingOnceSendsAnApprovalAndNoPromise(t *testing.T) {
	m, host := fixture(t)

	press(t, m, "a")

	sent := host.sent()
	if len(sent) != 1 {
		t.Fatalf("the instance was told %d things", len(sent))
	}

	if sent[0].Decision != "approve" {
		t.Errorf("the decision was %q", sent[0].Decision)
	}

	if sent[0].GrantSeconds != 0 {
		t.Errorf("approving once made a promise of %ds", sent[0].GrantSeconds)
	}
}

// TestDenyingSendsADenial.
func TestDenyingSendsADenial(t *testing.T) {
	m, host := fixture(t)

	press(t, m, "d")

	sent := host.sent()
	if len(sent) != 1 || sent[0].Decision != "deny" {
		t.Fatalf("the instance was told %+v", sent)
	}
}

// TestAPromiseIsAReachAndALength: decision V asks two questions, and the answer
// carries both. The narrower reach is what an answer that says nothing means,
// so this checks the one that has to be said explicitly.
func TestAPromiseIsAReachAndALength(t *testing.T) {
	m, host := fixture(t)

	press(t, m, "w")

	if m.mode != modeGrant {
		t.Fatal("w did not open the promise")
	}

	// The session is the default reach, and the machine is a choice.
	press(t, m, "right", "tab")

	// Two quarter-hours past the hour it opens on.
	press(t, m, "right", "right", "enter")

	sent := host.sent()
	if len(sent) != 1 {
		t.Fatalf("the instance was told %d things", len(sent))
	}

	if sent[0].Decision != "approve" {
		t.Errorf("the decision was %q", sent[0].Decision)
	}

	if sent[0].GrantScope != "machine" {
		t.Errorf("the promise reaches %q", sent[0].GrantScope)
	}

	if sent[0].GrantSeconds != 3600+2*900 {
		t.Errorf("the promise runs for %ds", sent[0].GrantSeconds)
	}
}

// TestAPromiseIsBoundedByWhatTheInstanceOffers: the surface draws the bound and
// the instance owns it, so the form refuses to dial past what it was given
// rather than sending something that will be refused (decision V).
func TestAPromiseIsBoundedByWhatTheInstanceOffers(t *testing.T) {
	m, host := fixture(t)

	press(t, m, "w", "tab")

	for range 40 {
		press(t, m, "L")
	}

	press(t, m, "enter")

	sent := host.sent()
	if len(sent) != 1 {
		t.Fatalf("the instance was told %d things", len(sent))
	}

	if sent[0].GrantSeconds != 8*3600 {
		t.Errorf("the promise runs for %ds, past the 8 hours offered",
			sent[0].GrantSeconds)
	}
}

// TestAnAnswerThatLostItsRaceLeavesTheCardUp: the usual reason an answer fails
// is that somebody else answered first, and the second-usual is that the daemon
// went away. Neither is a reason to stop showing a question that this terminal
// cannot know has been settled.
func TestAnAnswerThatLostItsRaceLeavesTheCardUp(t *testing.T) {
	m, host := fixture(t)

	host.refuse = "this request is no longer waiting"

	press(t, m, "a")

	if len(m.queue) != 1 {
		t.Fatal("the card went away on an answer that did not go through")
	}

	if !strings.Contains(m.render(), "no longer waiting") {
		t.Errorf("the screen does not say what happened:\n%s", m.render())
	}

	// And it can be answered again, rather than being stuck mid-answer.
	press(t, m, "d")

	if len(host.sent()) != 2 {
		t.Error("the card could not be answered a second time")
	}
}

// TestACardTakenAwayWithoutAnAnswerSaysSo: a request settled by a phone, a
// grant or the budget running out disappears off this screen, and somebody
// looking at it deserves to be told which of those it was rather than watching
// a card vanish.
func TestACardTakenAwayWithoutAnAnswerSaysSo(t *testing.T) {
	m, _ := fixture(t)

	m.Update(dismissMsg{id: "req-1"})

	if len(m.queue) != 0 {
		t.Fatal("the card is still there")
	}

	if !strings.Contains(m.render(), "settled without this terminal") {
		t.Errorf("the screen does not say what happened:\n%s", m.render())
	}
}

// TestQuittingWithSomethingWaitingAsksFirst: leaving takes this approver away
// and the request goes on waiting for whoever else can answer — which is
// ordinary, and is not a denial, and is still worth one keystroke of
// confirmation, because the person quitting is often the one it was waiting for.
func TestQuittingWithSomethingWaitingAsksFirst(t *testing.T) {
	m, _ := fixture(t)

	_, cmd := m.Update(keystroke("q"))
	if cmd != nil {
		t.Fatal("q with a request waiting quit straight away")
	}

	if !strings.Contains(m.render(), "Press q again") {
		t.Error("the screen does not say what the second q does")
	}

	if _, cmd := m.Update(keystroke("q")); cmd == nil {
		t.Error("the second q did not quit")
	}
}

// TestNothingWaitingSaysWhatWillHappen: this program spends nearly all of its
// life with an empty screen, and an empty screen that says nothing is
// indistinguishable from one that has stopped working.
func TestNothingWaitingSaysWhatWillHappen(t *testing.T) {
	host := &stub{view: gitView()}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")

	m.width = 100
	m.height = 40
	m.attached = true

	if cmd := m.stateCmd(); cmd != nil {
		m.Update(cmd())
	}

	screen := m.render()

	if !strings.Contains(screen, "Nothing is waiting") {
		t.Errorf("the idle screen reads:\n%s", screen)
	}

	// The budget is the daemon's and is worth saying, because it is the answer
	// to "how long have I got" (§9).
	if !strings.Contains(screen, "waits up to 1 hour") {
		t.Errorf("the idle screen does not say how long a request waits:\n%s",
			screen)
	}
}

// TestTheRestOfADiffCanBeFetched: the diff a request carries is capped because
// it travels with something somebody is waiting on, and that was never a
// statement about what an approver may see (§5).
func TestTheRestOfADiffCanBeFetched(t *testing.T) {
	m, host := fixture(t)

	host.full = bridge.DiffView{
		FilesChanged: 1,
		Insertions:   2,
		Deletions:    1,
		Files: []bridge.DiffFileView{{
			NewPath:    "agent/server.go",
			Insertions: 2,
			Deletions:  1,
			Hunks: []bridge.DiffHunkView{{
				Header: "@@ -150,4 +150,5 @@ func listen() {",
				Lines: []bridge.DiffLineView{
					{Kind: "added", Text: "\tthe rest of it"},
				},
			}},
		}},
	}

	press(t, m, "r", "n")

	if !strings.Contains(m.render(), "the rest of it") {
		t.Errorf("the fetched diff is not on screen:\n%s", m.render())
	}
}

// TestASealedInstanceSaysSoRatherThanSayingNothingIsWaiting: on a sealed store
// nothing *can* wait — the agent offers no keys, so a signature fails before it
// is a request — and a screen sitting empty and reassuring while every commit
// on the machine is refused is the wrong answer twice over (§10).
func TestASealedInstanceSaysSoRatherThanSayingNothingIsWaiting(t *testing.T) {
	host := &stub{view: gitView(), lock: bridge.StateSealed}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")

	m.width = 100
	m.height = 40
	m.attached = true

	if cmd := m.stateCmd(); cmd != nil {
		m.Update(cmd())
	}

	screen := m.render()

	if strings.Contains(screen, "Nothing is waiting") {
		t.Errorf("a sealed instance says nothing is waiting:\n%s", screen)
	}

	if !strings.Contains(screen, "sealed") {
		t.Errorf("the screen does not say the store is sealed:\n%s", screen)
	}

	// And it says the one thing that gets out of it, which a paired approver
	// cannot: the key is what is missing, not the answer.
	if !strings.Contains(screen, "ladulas unlock") {
		t.Errorf("the screen does not say how to open it:\n%s", screen)
	}
}

// TestTheStoreCanBeUnlockedFromHere: a terminal is often the only thing in
// front of somebody — an SSH session on a box whose window they cannot see — so
// the screen that says the store is sealed has to be the screen that opens it.
func TestTheStoreCanBeUnlockedFromHere(t *testing.T) {
	host := &stub{view: gitView(), lock: bridge.StateSealed}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")

	m.width = 100
	m.height = 40
	m.attached = true

	if cmd := m.stateCmd(); cmd != nil {
		m.Update(cmd())
	}

	if !strings.Contains(m.render(), "unlock the store") {
		t.Fatalf("a sealed store offers no way in:\n%s", m.render())
	}

	press(t, m, "u")

	if m.mode != modeUnlock {
		t.Fatal("u did not open the passphrase field")
	}

	press(t, m, "h", "u", "n", "t", "e", "r")

	// What was typed is drawn as dots and nowhere in the clear.
	screen := m.render()

	if strings.Contains(screen, "hunter") {
		t.Error("the passphrase is on screen in the clear")
	}

	if !strings.Contains(screen, "••••••") {
		t.Errorf("the field does not show what was typed:\n%s", screen)
	}

	press(t, m, "enter")

	if typed := host.typed(); len(typed) != 1 || typed[0] != "hunter" {
		t.Fatalf("the daemon was given %q", typed)
	}

	if m.lockWord() != bridge.StateUnlocked {
		t.Errorf("the store reads %q after unlocking", m.lockWord())
	}

	// And the screen goes back to being the screen that waits for requests.
	if m.mode != modeCard {
		t.Error("the passphrase field is still up after the store opened")
	}

	if !strings.Contains(m.render(), "The store is open") {
		t.Errorf("nothing says the store opened:\n%s", m.render())
	}
}

// TestAWrongPassphraseSaysSoAndKeepsTheField: the daemon's sentence, because it
// is the one that tells a wrong passphrase apart from a store that could not be
// opened at all — and nothing typed survives the attempt.
func TestAWrongPassphraseSaysSoAndKeepsTheField(t *testing.T) {
	host := &stub{
		view:  gitView(),
		lock:  bridge.StateSealed,
		wrong: "that is not the passphrase for this store",
	}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")

	m.width = 100
	m.height = 40
	m.attached = true

	if cmd := m.stateCmd(); cmd != nil {
		m.Update(cmd())
	}

	press(t, m, "u", "n", "o", "p", "e", "enter")

	if m.mode != modeUnlock {
		t.Error("a refused passphrase closed the field")
	}

	if len(m.typed) != 0 {
		t.Error("what was typed is still in the field after being sent")
	}

	if !strings.Contains(m.render(), "not the passphrase") {
		t.Errorf("the screen does not say what happened:\n%s", m.render())
	}
}

// TestTheWaitingClockIsTheRequestsOwn: a request this terminal joined was
// raised before it started (decision AL), so "waiting 0s" would be wrong about
// the one number somebody uses to decide whether to hurry.
func TestTheWaitingClockIsTheRequestsOwn(t *testing.T) {
	host := &stub{view: gitView()}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")

	m.width = 100
	m.height = 40
	m.attached = true

	raised := time.Now().Add(-40 * time.Minute)

	view := gitView()
	view.CreatedAt = raised.Format(time.RFC3339)

	m.present(presentMsg{id: "req-1", since: time.Now(), view: view})

	item := m.current()
	if item == nil {
		t.Fatal("the request is not on screen")
	}

	if waited := time.Since(item.since); waited < 39*time.Minute {
		t.Errorf("the card says it has been waiting %s", waited)
	}
}

// fakeRules is the tool rules as the front end hands them over.
type fakeRules struct {
	saved []frontend.ToolRule
}

func (r *fakeRules) ToolRules(string, *frontend.ToolRule) (frontend.ToolRules, error) {
	return frontend.ToolRules{Proposed: &frontend.ToolRule{
		ID: "gh-pr-view", Effect: "allow", Match: `{"command":"gh","argv":["pr","view","*"]}`,
	}}, nil
}

func (r *fakeRules) SaveToolRule(rule frontend.ToolRule) (frontend.ToolRules, error) {
	r.saved = append(r.saved, rule)

	return frontend.ToolRules{}, nil
}

func (r *fakeRules) DeleteToolRule(string) (frontend.ToolRules, error) {
	return frontend.ToolRules{}, nil
}

func (r *fakeRules) SetReadOnlyAutoApprove(bool) (frontend.ToolRules, error) {
	return frontend.ToolRules{}, nil
}

// `A` on a tool request shows the rule first, and only the second press saves
// it and approves the request (decision BC).
func TestAllowAlwaysShowsTheRuleBeforeSavingIt(t *testing.T) {
	host := &stub{view: bridge.RequestView{
		ID: "req-1", Kind: "tool-use", Title: "Run gh", Subject: "pr view 12",
		Details: []bridge.DetailView{{Label: "Agent machine", Value: "guppy", Asserted: true}},
	}}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")
	rules := &fakeRules{}
	m.rules = rules
	m.width, m.height, m.attached = 100, 40, true

	m.present(presentMsg{id: "req-1", since: time.Now(), view: host.view})

	press(t, m, "A")

	if len(rules.saved) != 0 || len(host.sent()) != 0 {
		t.Fatal("the first press saved or answered")
	}

	if !strings.Contains(m.current().note, "gh-pr-view") {
		t.Fatalf("the card does not show the rule: %q", m.current().note)
	}

	press(t, m, "A")

	if len(rules.saved) != 1 || rules.saved[0].ID != "gh-pr-view" {
		t.Fatalf("saved %+v", rules.saved)
	}

	if sent := host.sent(); len(sent) != 1 || sent[0].Decision != "approve" {
		t.Fatalf("the request was answered %+v", sent)
	}
}

// `A` means nothing on a signature: a signature is never remembered as a rule.
func TestAllowAlwaysIsNotOfferedForASignature(t *testing.T) {
	m, host := fixture(t)
	rules := &fakeRules{}
	m.rules = rules

	press(t, m, "A", "A")

	if len(rules.saved) != 0 || len(host.sent()) != 0 {
		t.Fatal("a signing request was answered by a rule key")
	}
}

// stillClock is a clock that moves only when a test moves it.
type stillClock struct{ at time.Time }

func (c *stillClock) now() time.Time { return c.at }

func (c *stillClock) advance(d time.Duration) { c.at = c.at.Add(d) }

// armingFixture is a card that has just come to the front, on a clock that
// stands still.
func armingFixture(t *testing.T, view bridge.RequestView) (*model, *stub, *stillClock) {
	t.Helper()

	host := &stub{view: view}
	m := newModel(frontend.NewAPI(host.handler()), "sock")
	m.width, m.height, m.attached = 100, 40, true

	clock := &stillClock{at: time.Unix(1_800_000_000, 0)}
	m.clock = clock.now

	m.present(presentMsg{id: "req-1", since: clock.at, view: view})

	return m, host, clock
}

// key presses one key now, by the model's own clock.
func key(m *model, name string) {
	_, cmd := m.Update(keystroke(name))
	run(m, cmd)
}

// TestApprovingWaitsForTheBar: enter and a are ignored while the card arms,
// the footer draws the bar filling in place of the key, and once it has
// filled a fresh press approves.
func TestApprovingWaitsForTheBar(t *testing.T) {
	m, host, clock := armingFixture(t, gitView())

	if footer := m.footer(); !strings.Contains(footer, "[▱▱▱▱▱ approve once]") {
		t.Errorf("a card that has just come up does not show the bar:\n%s", footer)
	}

	clock.advance(desktop.ArmTime * 3 / 5)

	if footer := m.footer(); !strings.Contains(footer, "[▰▰▰▱▱ approve once]") {
		t.Errorf("three fifths in, the footer says:\n%s", footer)
	}

	key(m, "enter")
	key(m, "a")

	if sent := host.sent(); len(sent) != 0 {
		t.Fatalf("a key before the bar filled sent %+v", sent)
	}

	if !strings.Contains(m.current().note, "once the bar fills") {
		t.Errorf("an early key says %q", m.current().note)
	}

	// Filled, and long enough after the early press that this is not the
	// same key still held down.
	clock.advance(desktop.ArmTime + heldGap)

	if footer := m.footer(); strings.Contains(footer, "▱") {
		t.Errorf("an armed card still draws the bar:\n%s", footer)
	}

	key(m, "enter")

	if sent := host.sent(); len(sent) != 1 || sent[0].Decision != "approve" {
		t.Fatalf("enter once armed sent %+v", sent)
	}
}

// TestAHeldKeyNeverApproves: with no key-up to go by, a key that keeps
// arriving close behind an ignored one is taken for the same key held down,
// and a key the terminal says is a repeat never counts.
func TestAHeldKeyNeverApproves(t *testing.T) {
	m, host, clock := armingFixture(t, gitView())

	// Held from before the card came up: a press every repeat interval,
	// well past the arming.
	for range 60 {
		key(m, "enter")
		clock.advance(40 * time.Millisecond)
	}

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter, IsRepeat: true})
	run(m, cmd)

	if sent := host.sent(); len(sent) != 0 {
		t.Fatalf("a held enter sent %+v", sent)
	}

	clock.advance(heldGap)
	key(m, "enter")

	if sent := host.sent(); len(sent) != 1 {
		t.Fatalf("a fresh enter after letting go sent %+v", sent)
	}
}

// TestTheFocusComingBackArmsAgain: a terminal that reports focus arms the
// card again when it gets it back.
func TestTheFocusComingBackArmsAgain(t *testing.T) {
	m, host, clock := armingFixture(t, gitView())

	clock.advance(time.Minute)
	_, _ = m.Update(tea.FocusMsg{})

	key(m, "enter")

	if sent := host.sent(); len(sent) != 0 {
		t.Fatalf("enter just after the focus came back sent %+v", sent)
	}

	clock.advance(desktop.RearmTime + heldGap)
	key(m, "enter")

	if sent := host.sent(); len(sent) != 1 {
		t.Fatalf("enter once armed again sent %+v", sent)
	}
}

// TestEnterNeverPairs: a pairing is agreed to with a, never enter, however
// long it has been up.
func TestEnterNeverPairs(t *testing.T) {
	view := bridge.RequestView{
		ID: "req-1", Kind: "pairing", Title: "Pairing request", Subject: "builder",
		Pairing: &bridge.PairingView{Name: "builder", Fingerprint: "SHA256:thepeer",
			LocalName: "workstation", LocalFingerprint: "SHA256:ourselves"},
	}

	m, host, clock := armingFixture(t, view)

	clock.advance(time.Minute)
	key(m, "enter")

	if sent := host.sent(); len(sent) != 0 {
		t.Fatalf("enter paired: %+v", sent)
	}

	clock.advance(time.Minute)
	key(m, "a")

	if sent := host.sent(); len(sent) != 1 || sent[0].Decision != "approve" {
		t.Fatalf("a on a pairing sent %+v", sent)
	}
}
