// Package broker is ladulas-broker (decision BD): it runs what a requester
// asks a trusted machine to run — a published command today — as the
// operator, after asking ladulasd. It holds no key and no secret, and it is a
// process of its own — ladulasd's child, `ladulasd child broker` (decision
// BO) — because what it runs is chosen by somebody else: a
// published command executed with the operator's credentials on an agent's
// say-so has no business in the address space that holds the store's key
// (decision Z's argument, one capability further).
//
// The published commands, the working-directory rules and the runner are
// docat's (github.com/ttab/docat, MIT, TT Nyhetsbyrån AB), brought in with
// their semantics: a command runs where its cwd_allow says, in a scratch
// directory when nothing says, with its output capped per stream and cut
// with a flag rather than failing. Its copyright notice is in NOTICE.
package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// CommandsFile is the published commands' file, in the broker's
// configuration directory: docat's commands.json as it was.
const CommandsFile = "commands.json"

// Command is one published command.
type Command struct {
	// Description tells an agent what the command is for.
	Description string `json:"description,omitempty"`
	// CwdAllow are the directories under which a requested cwd is valid. An
	// entry "project:<name>" is the synced project of that name, wherever
	// this machine keeps it (decision BK).
	CwdAllow []string `json:"cwd_allow,omitempty"`
	// CwdDefault is where the command runs when no cwd was requested.
	CwdDefault string `json:"cwd_default,omitempty"`
	// Timeout bounds the run.
	Timeout Duration `json:"timeout,omitempty"`
	// MaxOutputBytes caps captured output per stream.
	MaxOutputBytes int `json:"max_output_bytes,omitempty"`
	// Env is set in the command's environment over the operator's own. A
	// value may reference secrets in the env file syntax ({{local://…}},
	// {{vault://…}}), which ladulasd resolves for an approved run and for
	// nothing else (decision BQ).
	Env map[string]string `json:"env,omitempty"`
}

// CommandFile is commands.json.
type CommandFile struct {
	Commands map[string]Command `json:"commands"`
}

// Duration is a duration written as "2m" in JSON, or as nanoseconds.
type Duration time.Duration

// MarshalJSON writes the duration as a string.
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON reads a duration string or a number of nanoseconds.
func (d *Duration) UnmarshalJSON(data []byte) error {
	var s string

	if err := json.Unmarshal(data, &s); err == nil {
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("parse duration %q: %w", s, err)
		}

		*d = Duration(parsed)

		return nil
	}

	var n int64

	if err := json.Unmarshal(data, &n); err != nil {
		return fmt.Errorf("a duration is a string such as \"2m\" or nanoseconds: %w", err)
	}

	*d = Duration(n)

	return nil
}

// Published is the published commands, re-read when the file changes, since
// `ladulas commands publish` and a hand edit write it from outside the
// broker.
type Published struct {
	path string

	mu       sync.Mutex
	modTime  time.Time
	commands map[string]Command
}

// OpenPublished reads the commands in dir.
func OpenPublished(dir string) *Published {
	return &Published{path: filepath.Join(dir, CommandsFile)}
}

// Path is the file the commands are read from.
func (p *Published) Path() string {
	return p.path
}

// Commands returns the published commands, reading the file again if it
// changed. A file that does not exist publishes nothing.
func (p *Published) Commands() (map[string]Command, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	info, err := os.Stat(p.path)
	if errors.Is(err, fs.ErrNotExist) {
		p.commands, p.modTime = nil, time.Time{}

		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p.path, err)
	}

	if p.commands != nil && info.ModTime().Equal(p.modTime) {
		return p.commands, nil
	}

	file, err := ReadCommandFile(p.path)
	if err != nil {
		return nil, err
	}

	p.commands, p.modTime = file.Commands, info.ModTime()

	return p.commands, nil
}

// Command returns one published command.
func (p *Published) Command(name string) (Command, bool, error) {
	commands, err := p.Commands()
	if err != nil {
		return Command{}, false, err
	}

	cmd, ok := commands[name]

	return cmd, ok, nil
}

// Names lists the published commands, sorted.
func (p *Published) Names() ([]string, error) {
	commands, err := p.Commands()
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}

	sort.Strings(names)

	return names, nil
}

// ReadCommandFile reads commands.json; a missing file publishes nothing.
func ReadCommandFile(path string) (CommandFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return CommandFile{Commands: map[string]Command{}}, nil
	}

	if err != nil {
		return CommandFile{}, fmt.Errorf("read %s: %w", path, err)
	}

	var file CommandFile

	if err := json.Unmarshal(data, &file); err != nil {
		return CommandFile{}, fmt.Errorf("parse %s: %w", path, err)
	}

	if file.Commands == nil {
		file.Commands = map[string]Command{}
	}

	return file, nil
}

// WriteCommandFile writes commands.json through a temporary file.
func WriteCommandFile(path string, file CommandFile) error {
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the commands: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}

	tmp := path + ".tmp"

	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}

	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s into place: %w", path, err)
	}

	return nil
}

// ErrCwdNotAllowed is a requested working directory outside the command's
// cwd_allow roots.
var ErrCwdNotAllowed = errors.New("the requested directory is outside the command's cwd_allow")

// ExpandHome replaces a leading ~, alone or before a separator, with home.
func ExpandHome(home, path string) string {
	if home == "" {
		return path
	}

	if path == "~" {
		return home
	}

	if !strings.HasPrefix(path, "~/") {
		return path
	}

	return home + path[1:]
}

// ResolveCwd is the directory a run happens in: the requested one when it
// lies within a cwd_allow root, cwd_default when nothing was requested, and
// empty — a scratch directory — when there is no default either. A request
// under no root is ErrCwdNotAllowed, and a command with no cwd_allow allows
// no requested directory at all.
//
// With implicit, the request is the directory the caller happened to be in,
// and one the command does not allow falls back to cwd_default instead of
// being refused: an inherited directory is a preference, not a demand.
//
// Both sides are compared as symlinks resolve them, and the resolved path is
// what is returned, so the directory a run enters is the one that was
// checked: a symlink inside an allowed tree cannot run the command elsewhere
// while the card shows an in-tree path.
func ResolveCwd(cmd Command, home, requested string, implicit bool) (string, error) {
	if requested == "" {
		return ExpandHome(home, cmd.CwdDefault), nil
	}

	path := resolvePath(ExpandHome(home, requested))

	for _, root := range cmd.CwdAllow {
		if root == "" {
			continue
		}

		if within(path, resolvePath(ExpandHome(home, root))) {
			return path, nil
		}
	}

	if implicit {
		return ExpandHome(home, cmd.CwdDefault), nil
	}

	return "", fmt.Errorf("%w: %s", ErrCwdNotAllowed, requested)
}

func resolvePath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return filepath.Clean(path)
	}

	return resolved
}

// within reports whether path is root or below it, at a separator boundary,
// so that ~/Projects does not admit ~/Projects-old.
func within(path, root string) bool {
	if path == root {
		return true
	}

	if root == string(filepath.Separator) {
		return strings.HasPrefix(path, root)
	}

	return strings.HasPrefix(path, root+string(filepath.Separator))
}
