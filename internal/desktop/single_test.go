package desktop_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

func TestSingleInstanceHandsOver(t *testing.T) {
	// A short runtime directory: a unix socket path has a length limit that
	// a test's own temporary directory can pass.
	dir, err := os.MkdirTemp("", "ld")
	if err != nil {
		t.Fatalf("make a runtime directory: %v", err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the runtime directory: %v", err)
		}
	})

	t.Setenv("XDG_RUNTIME_DIR", dir)

	path, err := desktop.SinglePath()
	if err != nil {
		t.Fatalf("find the socket: %v", err)
	}

	if path != filepath.Join(dir, "ladulas", "desktop.sock") {
		t.Errorf("the socket is at %s", path)
	}

	shown := make(chan desktop.Route, 4)

	first, claimed, err := desktop.Claim(path, desktop.Home, func(route desktop.Route) {
		shown <- route
	}, nil)
	if err != nil {
		t.Fatalf("claim the session: %v", err)
	}

	if !claimed {
		t.Fatal("the first process did not get the session")
	}

	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat the socket's directory: %v", err)
	}

	if info.Mode().Perm() != 0o700 {
		t.Errorf("the socket's directory is %v", info.Mode().Perm())
	}

	// A second launch asks the first to show Home, and is told to go.
	second, claimed, err := desktop.Claim(path, desktop.Home, func(desktop.Route) {
		t.Error("the second process was asked to show something")
	}, nil)
	if err != nil {
		t.Fatalf("hand over: %v", err)
	}

	if claimed || second != nil {
		t.Fatal("a second process claimed the session")
	}

	select {
	case route := <-shown:
		if route != desktop.Home {
			t.Errorf("the first was asked to show %+v", route)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first process was never asked to show itself")
	}

	// A route with an id survives the trip.
	want := desktop.Route{Name: desktop.RouteRequest, ID: "a/b+c="}

	if _, claimed, err := desktop.Claim(path, want, nil, nil); err != nil || claimed {
		t.Fatalf("hand over a route: %v, claimed %v", err, claimed)
	}

	if route := <-shown; route != want {
		t.Errorf("the route arrived as %+v", route)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("give the session up: %v", err)
	}

	// Once the first is gone the next launch is the first again.
	next, claimed, err := desktop.Claim(path, desktop.Home, func(desktop.Route) {}, nil)
	if err != nil || !claimed {
		t.Fatalf("claim after the first left: %v, claimed %v", err, claimed)
	}

	if err := next.Close(); err != nil {
		t.Fatalf("give the session up: %v", err)
	}
}

func TestSingleInstanceTakesAStaleSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ld")
	if err != nil {
		t.Fatalf("make a runtime directory: %v", err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove the runtime directory: %v", err)
		}
	})

	path := filepath.Join(dir, "ladulas", "desktop.sock")

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	// What a process that died without closing leaves behind.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("leave a stale file: %v", err)
	}

	single, claimed, err := desktop.Claim(path, desktop.Home, func(desktop.Route) {}, nil)
	if err != nil || !claimed {
		t.Fatalf("claim over a stale socket: %v, claimed %v", err, claimed)
	}

	if err := single.Close(); err != nil {
		t.Fatalf("give the session up: %v", err)
	}
}

func TestSinglePathNeedsARuntimeDirectory(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")

	if _, err := desktop.SinglePath(); err == nil {
		t.Error("a socket path with no runtime directory")
	}
}
