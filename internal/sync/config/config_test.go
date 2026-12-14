package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
)

func TestDefaults(t *testing.T) {
	home := t.TempDir()

	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "/xdg/state")
	t.Setenv("XDG_CONFIG_HOME", "/xdg/config")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	clearSockets(t)

	cfg, err := config.Config{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	want := config.Config{
		StateDir:      "/xdg/state/ladulas/sync",
		ConfigDir:     configDir(t),
		SocketPath:    "/run/user/1000/ladulas/sync.sock",
		PsyncStateDir: "/xdg/state/psync",
		MCPSocket:     "/run/user/1000/ladulas/sync-mcp.sock",
	}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

func TestFallbacks(t *testing.T) {
	home := t.TempDir()

	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "relative/is/ignored")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	clearSockets(t)

	cfg, err := config.Config{}.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	want := config.Config{
		StateDir:      filepath.Join(home, ".local/state/ladulas/sync"),
		ConfigDir:     configDir(t),
		SocketPath:    filepath.Join(home, ".ladulas/sync.sock"),
		PsyncStateDir: filepath.Join(home, ".local/state/psync"),
		MCPSocket:     filepath.Join(home, ".ladulas/sync-mcp.sock"),
	}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
}

// clearSockets drops the socket overrides a developer's shell may export,
// as a Mac's has to without XDG_RUNTIME_DIR.
func clearSockets(t *testing.T) {
	t.Helper()

	for _, env := range []string{"LADULAS_SOCK", "LADULAS_SYNC_SOCK", "LADULAS_SYNC_MCP_SOCK"} {
		t.Setenv(env, "")
	}
}

// configDir is the platform's configuration directory with sync's under it:
// XDG_CONFIG_HOME or ~/.config on Linux, ~/Library/Application Support on a
// Mac, which os.UserConfigDir answers for both.
func configDir(t *testing.T) string {
	t.Helper()

	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}

	return filepath.Join(dir, "ladulas", "sync")
}

func TestOverridesKept(t *testing.T) {
	cfg, err := config.Config{
		StateDir:   "/a",
		ConfigDir:  "/b",
		SocketPath: "/c/s.sock",
	}.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	if cfg.StateDir != "/a" || cfg.ConfigDir != "/b" || cfg.SocketPath != "/c/s.sock" {
		t.Fatalf("overrides lost: %+v", cfg)
	}

	if cfg.DatabasePath() != "/a/sync.db" || cfg.BackupDir() != "/a/backups" {
		t.Fatalf("derived paths: %q %q", cfg.DatabasePath(), cfg.BackupDir())
	}
}

func TestEnsurePrivateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "x")

	tightened, err := config.EnsurePrivateDir(dir)
	if err != nil || tightened {
		t.Fatalf("create: %v %v", tightened, err)
	}

	err = os.Chmod(dir, 0o755)
	if err != nil {
		t.Fatal(err)
	}

	tightened, err = config.EnsurePrivateDir(dir)
	if err != nil || !tightened {
		t.Fatalf("tighten: %v %v", tightened, err)
	}

	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}

	if st.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
}

func TestCheckSocketPath(t *testing.T) {
	if err := config.CheckSocketPath("/run/user/1000/ladulas/sync.sock"); err != nil {
		t.Fatal(err)
	}

	if err := config.CheckSocketPath("/" + strings.Repeat("x", 120)); err == nil {
		t.Fatal("long path accepted")
	}
}
