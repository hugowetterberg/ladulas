package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Editing the published servers and commands from a screen (decision BQ).
//
// mcp.json and commands.json are hand-edited files as much as written ones,
// so an edit starts from the file as it stands and changes only the entry it
// is about, and within that entry only the fields this program knows: a key
// somebody added by hand, or that a newer MCP client understands, is carried
// through untouched. A file that does not parse is refused rather than
// replaced, as tools.json is (decision BC): writing it back with one entry
// changed would publish nothing else, and the file somebody was halfway
// through editing would be gone. Every write goes through a temporary file
// and a rename, so a reader never sees half a file.

// ErrConfigUnreadable is a configuration file that exists and does not parse.
var ErrConfigUnreadable = errors.New("the file does not parse; fix it by hand before saving from here")

// ErrNameTaken is a new entry whose name is already published.
var ErrNameTaken = errors.New("that name is already published")

// ErrNotPublished is an edit or a delete of an entry that is not there.
var ErrNotPublished = errors.New("that name is not published")

// The keys of an mcp.json entry this program writes. Anything else in an
// entry is kept as it was.
var serverKeys = []string{"type", "command", "args", "env", "url", "headers"}

// The keys of a commands.json entry this program writes.
var commandKeys = []string{
	"description", "cwd_allow", "cwd_default", "timeout", "max_output_bytes", "env",
}

// ValidName refuses a name a client could not ask for: empty, or with
// whitespace or a path separator in it.
func ValidName(name string) error {
	switch {
	case name == "":
		return errors.New("a name is needed")
	case strings.IndexFunc(name, unicode.IsSpace) >= 0:
		return errors.New("a name has no spaces in it")
	case strings.ContainsRune(name, '/'):
		return errors.New("a name has no / in it")
	}

	return nil
}

// Validate refuses an entry the broker could not start.
func (s MCPServer) Validate() error {
	switch s.Kind() {
	case ServerStdio:
		if strings.TrimSpace(s.Command) == "" {
			return errors.New("a local program needs a command")
		}
	case ServerHTTP:
		if strings.TrimSpace(s.URL) == "" {
			return errors.New("a remote server needs a URL")
		}
	default:
		return fmt.Errorf("unknown type %q", s.Type)
	}

	return validVariables(s.Env, "environment variable")
}

// Validate refuses an entry the broker could not run.
func (c Command) Validate() error {
	if c.Timeout < 0 {
		return errors.New("a timeout is not negative")
	}

	if c.MaxOutputBytes < 0 {
		return errors.New("an output cap is not negative")
	}

	return validVariables(c.Env, "environment variable")
}

func validVariables(vars map[string]string, what string) error {
	for name := range vars {
		if name == "" || strings.ContainsAny(name, "= \t\n") {
			return fmt.Errorf("%q is not a usable %s name", name, what)
		}
	}

	return nil
}

// PutServer adds the entry under name, or replaces the one called previous
// (renaming it when the two differ). An empty previous is a new entry, and a
// taken name refuses it.
func PutServer(path, previous, name string, entry MCPServer) error {
	if err := ValidName(name); err != nil {
		return err
	}

	if err := entry.Validate(); err != nil {
		return err
	}

	return editEntries(path, "mcpServers", func(entries map[string]json.RawMessage) error {
		fields, err := takeEntry(entries, previous, name)
		if err != nil {
			return err
		}

		set := map[string]any{
			"command": entry.Command,
			"args":    entry.Args,
			"env":     entry.Env,
			"url":     entry.URL,
			"headers": entry.Headers,
		}

		// stdio is the default, and docat's files leave it out.
		if entry.Kind() != ServerStdio {
			set["type"] = string(entry.Kind())
		} else if _, had := fields["type"]; had {
			set["type"] = string(ServerStdio)
		}

		if err := setFields(fields, serverKeys, set); err != nil {
			return err
		}

		if err := setReadOnly(fields, entry.ReadOnly()); err != nil {
			return err
		}

		return putEntry(entries, name, fields)
	})
}

// DeleteServer removes an entry from mcp.json.
func DeleteServer(path, name string) error {
	return editEntries(path, "mcpServers", func(entries map[string]json.RawMessage) error {
		if _, ok := entries[name]; !ok {
			return fmt.Errorf("%w: %s", ErrNotPublished, name)
		}

		delete(entries, name)

		return nil
	})
}

// PutCommand adds or replaces a commands.json entry, as PutServer does.
func PutCommand(path, previous, name string, cmd Command) error {
	if err := ValidName(name); err != nil {
		return err
	}

	if err := cmd.Validate(); err != nil {
		return err
	}

	return editEntries(path, "commands", func(entries map[string]json.RawMessage) error {
		fields, err := takeEntry(entries, previous, name)
		if err != nil {
			return err
		}

		set := map[string]any{
			"description":      cmd.Description,
			"cwd_allow":        cmd.CwdAllow,
			"cwd_default":      cmd.CwdDefault,
			"max_output_bytes": cmd.MaxOutputBytes,
			"env":              cmd.Env,
		}

		if cmd.Timeout != 0 {
			set["timeout"] = cmd.Timeout
		} else {
			set["timeout"] = nil
		}

		if err := setFields(fields, commandKeys, set); err != nil {
			return err
		}

		return putEntry(entries, name, fields)
	})
}

// DeleteCommand removes an entry from commands.json.
func DeleteCommand(path, name string) error {
	return editEntries(path, "commands", func(entries map[string]json.RawMessage) error {
		if _, ok := entries[name]; !ok {
			return fmt.Errorf("%w: %s", ErrNotPublished, name)
		}

		delete(entries, name)

		return nil
	})
}

// takeEntry is the entry being edited, as its fields, taken out of entries:
// the one called previous, or a fresh one for a new name.
func takeEntry(entries map[string]json.RawMessage, previous, name string) (map[string]json.RawMessage, error) {
	if previous == "" || previous != name {
		if _, taken := entries[name]; taken {
			return nil, fmt.Errorf("%w: %s", ErrNameTaken, name)
		}
	}

	if previous == "" {
		return map[string]json.RawMessage{}, nil
	}

	raw, ok := entries[previous]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotPublished, previous)
	}

	fields := map[string]json.RawMessage{}

	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("%w: the entry %s is not an object", ErrConfigUnreadable, previous)
	}

	delete(entries, previous)

	return fields, nil
}

func putEntry(entries map[string]json.RawMessage, name string, fields map[string]json.RawMessage) error {
	raw, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("encode %s: %w", name, err)
	}

	entries[name] = raw

	return nil
}

// setFields writes the known keys: a value that is empty takes its key out,
// so a cleared field does not linger as "" in the file.
func setFields(fields map[string]json.RawMessage, keys []string, values map[string]any) error {
	for _, key := range keys {
		value, ok := values[key]
		if !ok {
			continue
		}

		if empty(value) {
			delete(fields, key)

			continue
		}

		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode %s: %w", key, err)
		}

		fields[key] = raw
	}

	return nil
}

func empty(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case int:
		return v == 0
	case []string:
		return len(v) == 0
	case map[string]string:
		return len(v) == 0
	default:
		return false
	}
}

// setReadOnly writes docat.readOnly, keeping the rest of the docat object.
func setReadOnly(fields map[string]json.RawMessage, readOnly bool) error {
	docat := map[string]json.RawMessage{}

	if raw, ok := fields["docat"]; ok {
		if err := json.Unmarshal(raw, &docat); err != nil {
			return fmt.Errorf("%w: docat is not an object", ErrConfigUnreadable)
		}
	}

	if readOnly {
		docat["readOnly"] = json.RawMessage("true")
	} else {
		delete(docat, "readOnly")
	}

	if len(docat) == 0 {
		delete(fields, "docat")

		return nil
	}

	raw, err := json.Marshal(docat)
	if err != nil {
		return fmt.Errorf("encode docat: %w", err)
	}

	fields["docat"] = raw

	return nil
}

// editEntries reads the JSON object at path, hands fn its key member (an
// object of entries by name) and writes the result back. A file that does
// not exist starts empty; one that does not parse is refused.
func editEntries(path, key string, fn func(entries map[string]json.RawMessage) error) error {
	top := map[string]json.RawMessage{}

	data, err := os.ReadFile(path)

	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("read %s: %w", path, err)
	default:
		if err := json.Unmarshal(data, &top); err != nil {
			return fmt.Errorf("%s: %w (%w)", path, ErrConfigUnreadable, err)
		}
	}

	entries := map[string]json.RawMessage{}

	if raw, ok := top[key]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &entries); err != nil {
			return fmt.Errorf("%s: %w (%s is not an object)", path, ErrConfigUnreadable, key)
		}
	}

	if err := fn(entries); err != nil {
		return err
	}

	raw, err := json.Marshal(entries)
	if err != nil {
		return fmt.Errorf("encode %s: %w", key, err)
	}

	top[key] = raw

	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}

	return writeFileAtomic(path, append(out, '\n'))
}

// writeFileAtomic writes data through a temporary file beside path, synced
// and renamed into place, readable by this user only.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	name := tmp.Name()

	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o600)
	}

	if err == nil {
		err = tmp.Sync()
	}

	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}

	if err == nil {
		err = os.Rename(name, path)
	}

	if err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}
