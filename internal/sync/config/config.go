// Package config resolves where a psync instance keeps its state,
// configuration and local API socket.
//
// Every location can be overridden, by flag or environment variable, so that
// several instances can run side by side on one machine in tests. The
// defaults follow the design: state under $XDG_STATE_HOME/psync, config under
// os.UserConfigDir()/psync, and the socket under $XDG_RUNTIME_DIR/psync.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Environment variables that override the defaults. The CLI binds each of
// them to the flag of the same name (PSYNC_STATE_DIR is --state-dir).
const (
	EnvStateDir  = "PSYNC_STATE_DIR"
	EnvConfigDir = "PSYNC_CONFIG_DIR"
	EnvSocket    = "PSYNC_SOCKET"
	EnvPeerAddr  = "PSYNC_PEER_ADDR"
	EnvMCPAddr   = "PSYNC_MCP_ADDR"
)

const (
	// AppName is the directory name used under the XDG base directories.
	AppName = "psync"
	// SocketName is the file name of the local API socket.
	SocketName = "psync.sock"
	// DatabaseName is the file name of the state database.
	DatabaseName = "psync.db"
	// DefaultPeerAddr is where the peer listener binds: every interface,
	// so that a Tailscale address that appears after startup is covered
	// without rebinding.
	DefaultPeerAddr = ":8486"
	// DefaultMCPAddr is where the MCP server listens: loopback only, so
	// that Claude Code connects to http://127.0.0.1:8485/mcp with no
	// certificate to trust.
	DefaultMCPAddr = "127.0.0.1:8485"
)

// Config holds the resolved locations for one psync instance.
type Config struct {
	// StateDir holds the database, its backups and the machine's private
	// key. It is kept at mode 0700.
	StateDir string
	// ConfigDir holds configuration files.
	ConfigDir string
	// SocketPath is the unix socket the local API is served on. Its
	// directory is kept at mode 0700.
	SocketPath string
	// PeerAddr is the peer listener's address. Tests use 127.0.0.1:0
	// and read the bound address back from the daemon.
	PeerAddr string
	// MCPAddr is the MCP listener's address. It must be a loopback
	// address. Tests use 127.0.0.1:0 and read the bound address back
	// from the daemon.
	MCPAddr string
}

// DatabasePath is the path of the state database.
func (c Config) DatabasePath() string {
	return filepath.Join(c.StateDir, DatabaseName)
}

// BackupDir is where pre-migration database backups are written.
func (c Config) BackupDir() string {
	return filepath.Join(c.StateDir, "backups")
}

// Resolve fills in every empty field of c with its default.
func (c Config) Resolve() (Config, error) {
	var err error

	if c.StateDir == "" {
		c.StateDir, err = DefaultStateDir()
		if err != nil {
			return Config{}, err
		}
	}

	if c.ConfigDir == "" {
		c.ConfigDir, err = DefaultConfigDir()
		if err != nil {
			return Config{}, err
		}
	}

	if c.SocketPath == "" {
		c.SocketPath = DefaultSocketPath(c.StateDir)
	}

	if c.PeerAddr == "" {
		c.PeerAddr = DefaultPeerAddr
	}

	if c.MCPAddr == "" {
		c.MCPAddr = DefaultMCPAddr
	}

	for _, p := range []*string{&c.StateDir, &c.ConfigDir, &c.SocketPath} {
		abs, err := filepath.Abs(*p)
		if err != nil {
			return Config{}, fmt.Errorf("make %q absolute: %w", *p, err)
		}

		*p = abs
	}

	return c, nil
}

// DefaultStateDir is $XDG_STATE_HOME/psync, falling back to
// ~/.local/state/psync. The standard library has no state-dir function, so
// this follows the XDG base directory specification itself: a relative
// $XDG_STATE_HOME is ignored.
func DefaultStateDir() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, AppName), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve state directory: %w", err)
	}

	return filepath.Join(home, ".local", "state", AppName), nil
}

// DefaultConfigDir is os.UserConfigDir()/psync.
func DefaultConfigDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve config directory: %w", err)
	}

	return filepath.Join(dir, AppName), nil
}

// DefaultSocketPath is $XDG_RUNTIME_DIR/psync/psync.sock. Without a runtime
// directory (no login session, no lingering) it falls back to the state
// directory, which is private to the user as well.
func DefaultSocketPath(stateDir string) string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, AppName, SocketName)
	}

	return filepath.Join(stateDir, SocketName)
}

// EnsurePrivateDir creates dir with mode 0700, and tightens the mode of an
// existing directory that is accessible to group or others. It reports
// whether it had to tighten the mode.
func EnsurePrivateDir(dir string) (tightened bool, err error) {
	err = os.MkdirAll(dir, 0o700)
	if err != nil {
		return false, fmt.Errorf("create %q: %w", dir, err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		return false, fmt.Errorf("stat %q: %w", dir, err)
	}

	if !info.IsDir() {
		return false, fmt.Errorf("%q is not a directory", dir)
	}

	if info.Mode().Perm()&0o077 == 0 {
		return false, nil
	}

	err = os.Chmod(dir, info.Mode().Perm()&0o700)
	if err != nil {
		return false, fmt.Errorf("restrict mode of %q: %w", dir, err)
	}

	return true, nil
}

// ErrSocketPathTooLong is returned by CheckSocketPath.
var ErrSocketPathTooLong = errors.New("socket path too long")

// maxSocketPath is the usable length of sockaddr_un.sun_path on Linux,
// leaving room for the terminating NUL.
const maxSocketPath = 107

// CheckSocketPath fails early, with a clear message, for a socket path the
// kernel would refuse.
func CheckSocketPath(p string) error {
	if len(p) > maxSocketPath {
		return fmt.Errorf("%w: %q is %d bytes, the limit is %d",
			ErrSocketPathTooLong, p, len(p), maxSocketPath)
	}

	return nil
}
