package gitsync

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// stashEntry is one line of the refs/stash reflog: a stash.
type stashEntry struct {
	oid string
	// rest is the line after the two object IDs: the identity, the
	// time, the zone, a tab and the message.
	rest string
	time int64
}

// parseStashLine parses a reflog line, "<old> <new> <name> <email> <time>
// <zone>\t<message>".
func parseStashLine(line string) (stashEntry, bool) {
	fields := strings.SplitN(line, " ", 3)
	if len(fields) != 3 || !isOID(fields[0]) || !isOID(fields[1]) {
		return stashEntry{}, false
	}

	e := stashEntry{oid: fields[1], rest: fields[2]}

	// The time is the field before the zone, which ends the part before
	// the tab.
	head, _, _ := strings.Cut(e.rest, "\t")

	parts := strings.Fields(head)
	if len(parts) >= 2 {
		e.time, _ = strconv.ParseInt(parts[len(parts)-2], 10, 64)
	}

	return e, true
}

func parseStash(lines []string) []stashEntry {
	var out []stashEntry

	seen := make(map[string]bool)

	for _, line := range lines {
		e, ok := parseStashLine(line)
		if !ok || seen[e.oid] {
			continue
		}

		seen[e.oid] = true

		out = append(out, e)
	}

	return out
}

// stashLines renders entries as reflog lines, each one's old value being
// the entry before it.
func stashLines(entries []stashEntry) []string {
	out := make([]string, 0, len(entries))
	if len(entries) == 0 {
		return out
	}

	prev := strings.Repeat("0", len(entries[0].oid))

	for _, e := range entries {
		out = append(out, prev+" "+e.oid+" "+e.rest)
		prev = e.oid
	}

	return out
}

func (r repo) stashLogPath() string {
	return filepath.Join(r.gitDir, "logs", "refs", "stash")
}

// readStash reads the refs/stash reflog. A stash without a reflog is one
// entry: the ref's value.
func (r repo) readStash(refValue string) ([]stashEntry, error) {
	data, err := os.ReadFile(r.stashLogPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read stash reflog: %w", err)
	}

	entries := parseStash(strings.Split(string(data), "\n"))
	if len(entries) == 0 {
		entries = []stashEntry{{
			oid:  refValue,
			rest: "ladulas-sync <ladulas-sync@localhost> 0 +0000\tstash",
		}}
	}

	return entries, nil
}

// mergeStash merges the remote stash into the local one. base is the set
// both sides had when they last agreed. An entry only one side has is
// new there if the base does not have it, and was dropped by the other
// side if the base does. The result is ordered by time, so that the
// newest stash is stash@{0} on every machine.
func mergeStash(base map[string]bool, local, remote []stashEntry) (merged []stashEntry, changed bool) {
	inLocal := make(map[string]bool, len(local))
	inRemote := make(map[string]bool, len(remote))

	for _, e := range local {
		inLocal[e.oid] = true
	}

	for _, e := range remote {
		inRemote[e.oid] = true
	}

	for _, e := range local {
		if inRemote[e.oid] || !base[e.oid] {
			merged = append(merged, e)
		} else {
			// The peer dropped it.
			changed = true
		}
	}

	for _, e := range remote {
		if !inLocal[e.oid] && !base[e.oid] {
			merged = append(merged, e)
			changed = true
		}
	}

	if !changed {
		// Leave the local order alone when nothing came or went.
		return local, false
	}

	slices.SortStableFunc(merged, func(a, b stashEntry) int {
		return cmp.Or(cmp.Compare(a.time, b.time), cmp.Compare(a.oid, b.oid))
	})

	return merged, true
}

func stashSet(entries []stashEntry) map[string]bool {
	set := make(map[string]bool, len(entries))
	for _, e := range entries {
		set[e.oid] = true
	}

	return set
}

func sameStash(a, b []stashEntry) bool {
	return slices.EqualFunc(a, b, func(x, y stashEntry) bool { return x.oid == y.oid })
}

// fileLock is one of git's lock files, taken the way git takes it: by
// creating "<file>.lock" with O_EXCL.
type fileLock struct {
	path string
	f    *os.File
}

// lockFile takes the lock of a file in the repository. It returns
// errLocked when something else holds it.
func lockFile(path string) (*fileLock, error) {
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if err != nil {
		return nil, fmt.Errorf("create directory for lock: %w", err)
	}

	f, err := os.OpenFile(path+".lock", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("%w: %s.lock exists", errLocked, path)
	}

	if err != nil {
		return nil, fmt.Errorf("take lock: %w", err)
	}

	return &fileLock{path: path, f: f}, nil
}

// write writes content to the lock file and closes it.
func (l *fileLock) write(content string) error {
	_, err := l.f.WriteString(content)
	if err != nil {
		return errors.Join(fmt.Errorf("write: %w", err), l.f.Close())
	}

	err = l.f.Sync()
	if err != nil {
		return errors.Join(fmt.Errorf("sync: %w", err), l.f.Close())
	}

	err = l.f.Close()
	if err != nil {
		return fmt.Errorf("close: %w", err)
	}

	return nil
}

// commit writes content to the locked file by renaming the lock file
// over it, as git does.
func (l *fileLock) commit(content string) error {
	err := l.write(content)
	if err != nil {
		_ = os.Remove(l.path + ".lock")

		return fmt.Errorf("write %s: %w", l.path, err)
	}

	err = os.Rename(l.path+".lock", l.path)
	if err != nil {
		_ = os.Remove(l.path + ".lock")

		return fmt.Errorf("replace %s: %w", l.path, err)
	}

	return nil
}

// release drops the lock without changing the file.
func (l *fileLock) release() {
	_ = l.f.Close()
	_ = os.Remove(l.path + ".lock")
}

// writeStash replaces the stash with entries, of which there is at least
// one, under the lock of refs/stash: the reflog is rewritten, and the ref
// set to the newest entry. Writing the value into the lock file and
// renaming it over the ref is git's own protocol for a loose ref, and a
// loose ref takes precedence over a packed one. expected is the stash the merge was computed from; if the stash
// has changed since, nothing is written and errLocked is returned, so
// that the round is tried again.
func (r repo) writeStash(expected, entries []stashEntry) error {
	refPath := filepath.Join(r.gitDir, "refs", "stash")

	lock, err := lockFile(refPath)
	if err != nil {
		return err
	}

	current, err := r.currentStash()
	if err != nil {
		lock.release()

		return err
	}

	if !sameStash(current, expected) {
		lock.release()

		return fmt.Errorf("%w: the stash changed while it was merged", errLocked)
	}

	logPath := r.stashLogPath()

	err = os.MkdirAll(filepath.Dir(logPath), 0o755)
	if err != nil {
		lock.release()

		return fmt.Errorf("create reflog directory: %w", err)
	}

	tmp := logPath + ".ladulas-sync-" + strconv.FormatInt(time.Now().UnixNano(), 36)

	//nolint:gosec // git writes its reflogs 0644 too; the file is left as git would leave it.
	err = os.WriteFile(tmp, []byte(strings.Join(stashLines(entries), "\n")+"\n"), 0o644)
	if err != nil {
		_ = os.Remove(tmp)

		lock.release()

		return fmt.Errorf("write stash reflog: %w", err)
	}

	err = os.Rename(tmp, logPath)
	if err != nil {
		_ = os.Remove(tmp)

		lock.release()

		return fmt.Errorf("replace stash reflog: %w", err)
	}

	return lock.commit(entries[len(entries)-1].oid + "\n")
}

// currentStash reads the stash without running git, for use under the
// ref's lock: the reflog if the ref exists, loose or packed.
func (r repo) currentStash() ([]stashEntry, error) {
	value, err := r.rawRef(stashRef)
	if err != nil || value == "" {
		return nil, err
	}

	return r.readStash(value)
}

// rawRef reads a ref from the files backend directly: the loose file, or
// else its line in packed-refs. It returns an empty string for a ref
// that does not exist.
func (r repo) rawRef(name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(r.gitDir, filepath.FromSlash(name)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Not a loose ref; look in packed-refs.
	case err != nil:
		return "", fmt.Errorf("read %s: %w", name, err)
	default:
		return strings.TrimSpace(string(data)), nil
	}

	packed, err := os.ReadFile(filepath.Join(r.gitDir, "packed-refs"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read packed-refs: %w", err)
	}

	for line := range strings.SplitSeq(string(packed), "\n") {
		oid, ref, ok := strings.Cut(line, " ")
		if ok && ref == name && isOID(oid) {
			return oid, nil
		}
	}

	return "", nil
}
