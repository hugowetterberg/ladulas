package desktop_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/app"
	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// observingScreen records what the desktop tells the window, and when.
type observingScreen struct {
	mu       sync.Mutex
	trays    []stamped[desktop.Tray]
	observed []stamped[desktop.Observed]
}

type stamped[T any] struct {
	at time.Time
	v  T
}

func (s *observingScreen) OpenPopup(*bridge.PendingRequest) {}

func (s *observingScreen) ClosePopup(string) {}

func (s *observingScreen) ShowMain(desktop.Route) {}

func (s *observingScreen) SetTray(tray desktop.Tray) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.trays = append(s.trays, stamped[desktop.Tray]{time.Now(), tray})
}

func (s *observingScreen) Observed(event desktop.Observed) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.observed = append(s.observed, stamped[desktop.Observed]{time.Now(), event})
}

func (s *observingScreen) Notify(string, string) {}

// lockSaid is when the window was first told the store is in state, at or
// after since.
func (s *observingScreen) lockSaid(state string, since time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, o := range s.observed {
		if !o.at.Before(since) && !o.v.Lost &&
			o.v.Topic == ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK &&
			o.v.Instance.Lock != nil && o.v.Instance.Lock.State == state {
			return o.at, true
		}
	}

	return time.Time{}, false
}

// saw says the window was told about topic, at or after since.
func (s *observingScreen) saw(topic desktop.Topic, since time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, o := range s.observed {
		if !o.at.Before(since) && o.v.Topic == topic {
			return true
		}
	}

	return false
}

// keys is how many stored keys the last event's model lists.
func (s *observingScreen) keys() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.observed) == 0 {
		return 0
	}

	return len(s.observed[len(s.observed)-1].v.Instance.Keys)
}

// trayRanked is when the tray was first drawn at rank, at or after since.
func (s *observingScreen) trayRanked(rank desktop.Rank, since time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, tr := range s.trays {
		if !tr.at.Before(since) && tr.v.Rank == rank {
			return tr.at, true
		}
	}

	return time.Time{}, false
}

// TestALockEventReachesTheTrayAndTheGate seals a running daemon under a
// desktop and holds the store's new state to reaching the tray and the
// window's gate inside the 300 ms a person notices (decision CE). Nothing in
// the path reads the instance or builds a page: the window is told by the
// stream alone.
func TestALockEventReachesTheTrayAndTheGate(t *testing.T) {
	socket := startDaemon(t)
	screen, desk := runDesktop(t, socket)

	start := time.Now()

	waitFor(t, "the stream to say the store is open", func() bool {
		_, ok := screen.lockSaid(bridge.StateUnlocked, start)

		return ok && desk.Attached()
	})

	sealed := time.Now()

	_, err := localapi.NewClient(socket).Control().Lock(context.Background(),
		connect.NewRequest(&ladulasv1.LockRequest{Seal: true}))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	const budget = 300 * time.Millisecond

	waitFor(t, "the window to be told of the seal", func() bool {
		_, ok := screen.lockSaid(bridge.StateSealed, sealed)

		return ok
	})

	told, _ := screen.lockSaid(bridge.StateSealed, sealed)
	if took := told.Sub(sealed); took > budget {
		t.Errorf("the gate heard of the seal after %v", took)
	}

	drawn, ok := screen.trayRanked(desktop.RankSealed, sealed)
	if !ok {
		t.Fatal("the tray was not drawn sealed")
	}

	if took := drawn.Sub(sealed); took > budget {
		t.Errorf("the tray said sealed after %v", took)
	}

	// The tray is drawn before the window hears, so the two never disagree
	// for longer than the window takes to paint.
	if drawn.After(told) {
		t.Error("the window heard of the seal before the tray was drawn")
	}

	if desk.Tray().Rank != desktop.RankSealed {
		t.Errorf("the desktop's tray says %v", desk.Tray().Rank)
	}
}

// TestTheWindowIsToldWhatItWatches: a hidden window is told the store's state
// and nothing a page draws; shown, it is told its page's topics, as the model
// the page draws from, and a write reaches it without anybody asking.
func TestTheWindowIsToldWhatItWatches(t *testing.T) {
	socket := startDaemon(t)
	screen, desk := runDesktop(t, socket)

	start := time.Now()

	waitFor(t, "the lock topic", func() bool {
		_, ok := screen.lockSaid(bridge.StateUnlocked, start)

		return ok
	})

	if screen.saw(desktop.TopicKeys, start) {
		t.Fatal("a hidden window was told about keys")
	}

	desk.Watch(desktop.Route{Name: desktop.RouteKeys}, true)

	waitFor(t, "the keys topic", func() bool {
		return screen.saw(desktop.TopicKeys, start)
	})

	held := screen.keys()

	// The topics joining go out one after another, so the endorsements
	// may follow the keys rather than come with them.
	waitFor(t, "the Keys page's endorsements", func() bool {
		return screen.saw(desktop.TopicEndorsements, start)
	})

	if screen.saw(desktop.TopicGrants, start) {
		t.Error("the Keys page was told about grants, which it does not draw")
	}

	generated := time.Now()

	_, err := localapi.NewClient(socket).Control().GenerateKey(context.Background(),
		connect.NewRequest(&ladulasv1.GenerateKeyRequest{Label: "fresh"}))
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}

	waitFor(t, "the new key", func() bool {
		return screen.keys() == held+1
	})

	if took := time.Since(generated); took > 300*time.Millisecond {
		t.Errorf("the new key took %v to reach the window", took)
	}
}

// runDesktop runs a desktop against the daemon at socket, drawing on a screen
// that records what it is told.
func runDesktop(t *testing.T, socket string) (*observingScreen, *desktop.Desktop) {
	t.Helper()

	screen := &observingScreen{}

	desk, err := desktop.New(desktop.Options{
		Client: localapi.NewClient(socket),
		Screen: screen,
		Logger: quietLogger(),
	})
	if err != nil {
		t.Fatalf("build the desktop: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})

	go func() {
		defer close(stopped)

		if err := desk.Run(ctx); err != nil {
			t.Errorf("run the desktop: %v", err)
		}
	}()

	t.Cleanup(func() {
		cancel()

		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Error("the desktop did not stop")
		}
	})

	return screen, desk
}

// startDaemon is a running instance with an open store, and its control
// socket.
func startDaemon(t *testing.T) string {
	t.Helper()

	// A socket path has to fit in sun_path, and a test temporary directory
	// does not always leave room.
	runtime, err := os.MkdirTemp("", "ldl")
	if err != nil {
		t.Fatalf("runtime directory: %v", err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(runtime); err != nil {
			t.Errorf("clean up: %v", err)
		}
	})

	cfg := app.Config{
		DataDir:       t.TempDir(),
		ConfigDir:     t.TempDir(),
		SocketPath:    filepath.Join(runtime, "agent.sock"),
		ControlSocket: filepath.Join(runtime, "control.sock"),
		InstanceName:  "desktop",
		PeerListen:    "127.0.0.1:0",
		NoKeyring:     true,
		Passphrase: func(string, bool) ([]byte, error) {
			return []byte("the store passphrase"), nil
		},
	}

	created, err := app.Create(cfg)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)

	go func() {
		served <- created.Serve(ctx)
	}()

	t.Cleanup(func() {
		cancel()

		select {
		case err := <-served:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the instance did not stop")
		}

		if err := created.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})

	waitFor(t, "the control socket", func() bool {
		_, err := os.Stat(cfg.ControlSocket)

		return err == nil
	})

	return cfg.ControlSocket
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(2 * time.Millisecond)
	}
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
