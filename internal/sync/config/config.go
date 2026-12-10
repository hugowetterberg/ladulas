// Package config resolves where ladulas-sync keeps its state, configuration
// and sockets.
//
// Every location can be overridden, by flag or environment variable, so that
// several instances can run side by side on one machine in tests. The
// defaults are Ladulås's (decision BI): state under
// $XDG_STATE_HOME/ladulas/sync, configuration under
// os.UserConfigDir()/ladulas/sync, and the sockets beside ladulasd's control
// socket. psync's own state directory is only read: by the importer, and for
// the lock that keeps an old psync daemon from running beside this one.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hugowetterberg/ladulas/internal/localapi"
)

// Environment variables that override the defaults. The CLI binds each of
// them to the flag of the same name (PSYNC_STATE_DIR is --state-dir).
const (
	EnvStateDir   = "LADULAS_SYNC_STATE_DIR"
	EnvConfigDir  = "LADULAS_SYNC_CONFIG_DIR"
	EnvSocket     = localapi.SyncSocketEnv
	EnvPeerSocket = localapi.SyncPeerSocketEnv
	EnvMCPAddr    = "LADULAS_SYNC_MCP_ADDR"
)

const (
	// AppName is the directory name used under the XDG base directories,
	// and Subdir the one inside it.
	AppName = "ladulas"
	Subdir  = "sync"
	// SocketName is the file name of the local API socket.
	SocketName = "sync.sock"
	// DatabaseName is the file name of the state database.
	DatabaseName = "sync.db"
	// LockName is the file in the state directory whose flock keeps two
	// daemons off one database.
	LockName = "sync.lock"
	// PsyncAppName and PsyncLockName are psync's state directory name and
	// lock file, which ladulas-sync takes as well (see PsyncLockPath).
	PsyncAppName  = "psync"
	PsyncLockName = "psync.lock"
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
	// PeerSocket is the unix socket ladulasd hands peers' calls to
	// (decision BI): sync listens on no network address of its own.
	PeerSocket string
	// PsyncStateDir is psync's state directory, read by the importer and
	// locked so that psync cannot start beside this daemon.
	PsyncStateDir string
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
		c.SocketPath = localapi.DefaultSyncSocketPath()
	}

	if c.PsyncStateDir == "" {
		c.PsyncStateDir, err = DefaultPsyncStateDir()
		if err != nil {
			return Config{}, err
		}
	}

	if c.PeerSocket == "" {
		c.PeerSocket = localapi.DefaultSyncPeerSocketPath()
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

// DefaultStateDir is $XDG_STATE_HOME/ladulas/sync, falling back to
// ~/.local/state/ladulas/sync.
func DefaultStateDir() (string, error) {
	base, err := stateHome()
	if err != nil {
		return "", err
	}

	return filepath.Join(base, AppName, Subdir), nil
}

// DefaultPsyncStateDir is where psync kept its state: $XDG_STATE_HOME/psync.
func DefaultPsyncStateDir() (string, error) {
	base, err := stateHome()
	if err != nil {
		return "", err
	}

	return filepath.Join(base, PsyncAppName), nil
}

// stateHome is $XDG_STATE_HOME, falling back to ~/.local/state. The
// standard library has no state-dir function, so this follows the XDG base
// directory specification itself: a relative $XDG_STATE_HOME is ignored.
func stateHome() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" && filepath.IsAbs(dir) {
		return dir, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve state directory: %w", err)
	}

	return filepath.Join(home, ".local", "state"), nil
}

// DefaultConfigDir is os.UserConfigDir()/ladulas/sync.
func DefaultConfigDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve config directory: %w", err)
	}

	return filepath.Join(dir, AppName, Subdir), nil
}

// PsyncLockPath is psync's lock file.
func (c Config) PsyncLockPath() string {
	return filepath.Join(c.PsyncStateDir, PsyncLockName)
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
