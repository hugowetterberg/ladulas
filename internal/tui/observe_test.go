package tui

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// What the terminal does with the Observe stream (decision CE): an event
// changes what is on screen, and nothing reads the state it carries on a
// clock or because the stream spoke.

// counted is the stub's bridge with a count of the reads the stream replaced:
// the lock state and the settings.
func counted(host *stub, reads *atomic.Int32) http.Handler {
	inner := host.handler()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet &&
			(r.URL.Path == "/api/v1/lock" || r.URL.Path == "/api/v1/settings") {
			reads.Add(1)
		}

		inner.ServeHTTP(w, r)
	})
}

func lockEvent(state ladulasv1.LockState, reason string) observedMsg {
	return observedMsg{event: &ladulasv1.ObserveEvent{
		Topic: desktop.TopicLock,
		State: &ladulasv1.ObserveEvent_Lock{Lock: &ladulasv1.ObservedLock{
			State:  state,
			Reason: reason,
		}},
	}}
}

func settingsEvent(timeout time.Duration) observedMsg {
	return observedMsg{event: &ladulasv1.ObserveEvent{
		Topic: desktop.TopicSettings,
		State: &ladulasv1.ObserveEvent_Settings{Settings: &ladulasv1.ObservedSettings{
			Policy: &ladulasv1.SettingsResponse{
				SignTimeout: durationpb.New(timeout),
			},
		}},
	}}
}

// TestAnEventChangesTheScreenWithoutAFetch: a seal elsewhere reaches this
// screen as an event, and the screen draws it from the event alone — no read
// of the lock state or the settings, then or on any tick after.
func TestAnEventChangesTheScreenWithoutAFetch(t *testing.T) {
	var reads atomic.Int32

	host := &stub{view: gitView()}
	m := newModel(frontend.NewAPI(counted(host, &reads)), "sock")
	m.width, m.height = 100, 40

	// The approval stream attaches after the observe stream has spoken, so
	// there is nothing to read.
	_, cmd := m.Update(lockEvent(ladulasv1.LockState_LOCK_STATE_UNLOCKED, ""))
	run(m, cmd)
	_, cmd = m.Update(settingsEvent(2 * time.Hour))
	run(m, cmd)
	_, cmd = m.Update(attachedMsg(true))
	run(m, cmd)

	screen := m.render()

	if !strings.Contains(screen, "Nothing is waiting") ||
		!strings.Contains(screen, "waits up to 2 hours") {
		t.Fatalf("the open store is not drawn from the stream:\n%s", screen)
	}

	_, cmd = m.Update(lockEvent(ladulasv1.LockState_LOCK_STATE_SEALED, "sealed from the window"))
	run(m, cmd)

	screen = m.render()

	if strings.Contains(screen, "Nothing is waiting") ||
		!strings.Contains(screen, "sealed") ||
		!strings.Contains(screen, "sealed from the window") {
		t.Errorf("the seal is not on screen after its event:\n%s", screen)
	}

	// The clock goes on, and asks for nothing.
	for range 8 {
		m.Update(tickMsg(time.Now()))
	}

	if n := reads.Load(); n != 0 {
		t.Errorf("the screen read the state %d times with the stream up", n)
	}
}

// TestAReadDoesNotOverruleTheStream: a read that set out before a seal and
// came back after it says the store is open. While the stream is up, it is
// the one that says what the store is.
func TestAReadDoesNotOverruleTheStream(t *testing.T) {
	m, _ := fixture(t)

	m.Update(lockEvent(ladulasv1.LockState_LOCK_STATE_SEALED, ""))
	m.Update(stateMsg{lock: &bridge.LockView{State: bridge.StateUnlocked}})

	if got := m.lockWord(); got != bridge.StateSealed {
		t.Errorf("a stale read turned the store %q under the stream", got)
	}
}

// TestALostStreamReadsOnce: when the stream breaks the state it said no
// longer holds, so it is read once — and not again for every attempt to
// bring the stream back.
func TestALostStreamReadsOnce(t *testing.T) {
	var reads atomic.Int32

	host := &stub{view: gitView(), lock: bridge.StateLocked}
	m := newModel(frontend.NewAPI(counted(host, &reads)), "sock")
	m.attached = true

	m.Update(lockEvent(ladulasv1.LockState_LOCK_STATE_UNLOCKED, ""))

	_, cmd := m.Update(observeLostMsg{})
	run(m, cmd)

	if m.lockWord() != bridge.StateLocked {
		t.Errorf("after the stream broke the store reads %q, not the daemon's word",
			m.lockWord())
	}

	before := reads.Load()

	for range 3 {
		_, cmd = m.Update(observeLostMsg{})
		run(m, cmd)
	}

	if reads.Load() != before {
		t.Error("every failed attempt to reopen the stream read the state again")
	}
}

// TestTheScreenSaysWhatItWatches: every screen draws the lock and the
// settings; the Tools pages watch the tools topic as well, and leaving them
// stops it.
func TestTheScreenSaysWhatItWatches(t *testing.T) {
	m, _, _ := toolsFixture(t)

	var sets [][]desktop.Topic

	m.watch = func(topics []desktop.Topic) {
		sets = append(sets, topics)
	}

	m.watchTopics()
	press(t, m, "t")
	press(t, m, "?")
	press(t, m, "esc")
	press(t, m, "esc")

	want := [][]desktop.Topic{
		{desktop.TopicLock, desktop.TopicSettings},
		{desktop.TopicLock, desktop.TopicSettings, desktop.TopicTools},
		{desktop.TopicLock, desktop.TopicSettings},
	}

	if !slices.EqualFunc(sets, want, slices.Equal) {
		t.Errorf("the screen watched %v, want %v", sets, want)
	}
}

// TestAToolsEventReadsThePagesAgain: an entry written somewhere else — the
// window, the CLI — reaches the open Tools pages through the tools topic.
func TestAToolsEventReadsThePagesAgain(t *testing.T) {
	m, _, daemon := toolsFixture(t)

	press(t, m, "t")

	daemon.mu.Lock()
	daemon.cfg.Servers = append(daemon.cfg.Servers, frontend.MCPServer{
		Name: "linear", Type: "stdio", Command: "linear-mcp",
	})
	daemon.mu.Unlock()

	_, cmd := m.Update(observedMsg{event: &ladulasv1.ObserveEvent{
		Topic: desktop.TopicTools,
		State: &ladulasv1.ObserveEvent_Tools{Tools: &ladulasv1.ObservedTools{McpServers: 3}},
	}})
	run(m, cmd)

	if screen := plain(m); !strings.Contains(screen, "[MCP servers 3]") ||
		!strings.Contains(screen, "linear") {
		t.Errorf("the pages were not read again on the event:\n%s", screen)
	}
}
