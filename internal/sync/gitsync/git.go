package gitsync

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// errNotRepo is returned for a .git directory that is not a repository
// yet, or not any more.
var errNotRepo = errors.New("not a git repository")

// errLocked is returned when git, or ladulas-sync, could not take one of the
// repository's locks because something else holds it.
var errLocked = errors.New("repository is locked")

// repo is a repository on disk.
type repo struct {
	git string
	// gitDir is the absolute path of the .git directory, workTree the
	// directory it lies in.
	gitDir   string
	workTree string
	// paused: this machine paused the repository's project, so it is
	// not replicated until the project resumes.
	paused bool
}

// inherited environment variables that would point git somewhere else.
var droppedEnv = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_NAMESPACE": true, "GIT_COMMON_DIR": true, "GIT_CEILING_DIRECTORIES": true,
}

func gitEnv(r repo) []string {
	env := make([]string, 0, len(os.Environ())+5)

	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !droppedEnv[name] {
			env = append(env, kv)
		}
	}

	return append(env,
		"GIT_DIR="+r.gitDir,
		"GIT_WORK_TREE="+r.workTree,
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
	)
}

// command builds a git command for the repository. Hooks are off: a ref
// update ladulas-sync makes is replication, not the user's own action, and a
// reference-transaction hook must not run for it. Nothing ladulas-sync runs
// starts a gc either; each machine's own git does that.
func (r repo) command(ctx context.Context, args ...string) *exec.Cmd {
	full := append([]string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "gc.auto=0",
		"-c", "maintenance.auto=false",
	}, args...)

	//nolint:gosec // r.git is the git binary ladulas-sync looked up, and ladulas-sync builds the arguments.
	cmd := exec.CommandContext(ctx, r.git, full...)
	cmd.Dir = r.workTree
	cmd.Env = gitEnv(r)

	return cmd
}

// gitError is a failed git command.
type gitError struct {
	args   []string
	stderr string
	err    error
}

func (e *gitError) Error() string {
	msg := strings.TrimSpace(e.stderr)
	if len(msg) > 400 {
		msg = msg[:400]
	}

	return fmt.Sprintf("git %s: %v: %s", strings.Join(e.args, " "), e.err, msg)
}

func (e *gitError) Unwrap() error { return e.err }

// Is makes a failure to take a lock match errLocked.
func (e *gitError) Is(target error) bool {
	return target == errLocked && isLockMessage(e.stderr)
}

func isLockMessage(stderr string) bool {
	return strings.Contains(stderr, ".lock': File exists") ||
		strings.Contains(stderr, "Unable to create") && strings.Contains(stderr, ".lock")
}

// exitCode returns the exit status of a failed git command, or -1.
func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}

	return -1
}

// run runs git with the given input and returns its output.
func (r repo) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer

	cmd := r.command(ctx, args...)
	cmd.Stdin = stdin
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		return stdout.Bytes(), &gitError{args: args, stderr: stderr.String(), err: err}
	}

	return stdout.Bytes(), nil
}

// isRepo reports whether the .git directory holds what git needs to see
// a repository there.
func (r repo) isRepo() bool {
	for _, name := range []string{headRef, objectsDir, refsDir} {
		_, err := os.Lstat(filepath.Join(r.gitDir, name))
		if err != nil {
			return false
		}
	}

	return true
}

// unsupported says why the repository cannot be replicated, or returns
// an empty string.
func (r repo) unsupported() string {
	if r.paused {
		return UnsupportedPaused
	}

	info, err := os.Lstat(filepath.Join(r.gitDir, "reftable"))
	if err == nil && info.IsDir() {
		return UnsupportedReftable
	}

	return ""
}

// initSkeleton makes an existing, empty .git directory a repository: the
// directories and the HEAD git looks for. It does not run "git init",
// which would write a config file; the config is synced as a file.
func (r repo) initSkeleton(head string) error {
	for _, dir := range []string{objectsDir, refsDir, "refs/heads", "refs/tags"} {
		err := os.MkdirAll(filepath.Join(r.gitDir, dir), 0o755)
		if err != nil {
			return fmt.Errorf("create repository skeleton: %w", err)
		}
	}

	if !strings.HasPrefix(head, symrefPrefix) {
		head = symrefPrefix + "refs/heads/main"
	}

	f, err := os.OpenFile(filepath.Join(r.gitDir, headRef),
		os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("create HEAD: %w", err)
	}

	_, err = f.WriteString(head + "\n")

	return errors.Join(err, f.Close())
}

// objectFormat is the repository's hash algorithm, "sha1" or "sha256".
func (r repo) objectFormat(ctx context.Context) (string, error) {
	out, err := r.run(ctx, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(out)), nil
}

// perWorktree are ref namespaces that belong to one working tree, and are
// not replicated. refs/stash is replicated through its reflog.
var perWorktree = []string{"refs/bisect/", "refs/worktree/", "refs/rewritten/"}

const (
	stashRef     = "refs/stash"
	headRef      = "HEAD"
	symrefPrefix = "ref: "
)

// The directories in .git that hold the object database and the loose
// refs.
const (
	objectsDir = "objects"
	refsDir    = "refs"
)

func replicated(name string) bool {
	if name == stashRef {
		return false
	}

	for _, p := range perWorktree {
		if strings.HasPrefix(name, p) {
			return false
		}
	}

	return true
}

// snapshot is the replicated state of a repository.
type snapshot struct {
	// refs holds every replicated ref, HEAD included. A value is an
	// object ID, or "ref: <name>" for a symbolic ref.
	refs map[string]string
	// stash holds the entries of the refs/stash reflog, oldest first.
	stash []stashEntry
}

// readSnapshot reads the refs of a repository, whatever their storage.
func (r repo) readSnapshot(ctx context.Context) (*snapshot, error) {
	if !r.isRepo() {
		return nil, errNotRepo
	}

	out, err := r.run(ctx, nil, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(symref)")
	if err != nil {
		return nil, err
	}

	s := snapshot{refs: make(map[string]string)}
	hasStash := ""

	for line := range strings.SplitSeq(string(out), "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 {
			continue
		}

		name, oid, symref := parts[0], parts[1], parts[2]

		if name == stashRef {
			hasStash = oid

			continue
		}

		if !replicated(name) {
			continue
		}

		if symref != "" {
			s.refs[name] = symrefPrefix + symref
		} else {
			s.refs[name] = oid
		}
	}

	head, err := r.readHead()
	if err != nil {
		return nil, err
	}

	s.refs[headRef] = head

	if hasStash != "" {
		s.stash, err = r.readStash(hasStash)
		if err != nil {
			return nil, err
		}
	}

	return &s, nil
}

// readHead reads HEAD: "ref: <name>", or an object ID when detached.
func (r repo) readHead() (string, error) {
	data, err := os.ReadFile(filepath.Join(r.gitDir, headRef))
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNotRepo
	}

	if err != nil {
		return "", fmt.Errorf("read HEAD: %w", err)
	}

	v := strings.TrimSpace(string(data))

	if target, ok := strings.CutPrefix(v, "ref:"); ok {
		return symrefPrefix + strings.TrimSpace(target), nil
	}

	if !isOID(v) {
		return "", fmt.Errorf("HEAD holds neither a ref nor an object ID: %q", v)
	}

	return v, nil
}

// isOID reports whether s is a full SHA-1 or SHA-256 object ID in hex.
func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}

	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

func isSymref(v string) bool {
	return strings.HasPrefix(v, symrefPrefix)
}

// missing returns the object IDs the repository does not have.
func (r repo) missing(ctx context.Context, oids []string) ([]string, error) {
	if len(oids) == 0 {
		return nil, nil
	}

	out, err := r.run(ctx, strings.NewReader(strings.Join(oids, "\n")+"\n"),
		"cat-file", "--batch-check=%(objectname)")
	if err != nil {
		return nil, err
	}

	var miss []string

	for line := range strings.SplitSeq(string(out), "\n") {
		if oid, ok := strings.CutSuffix(line, " missing"); ok {
			miss = append(miss, oid)
		}
	}

	return miss, nil
}

// connected reports whether the objects, and everything reachable from
// them, are in the repository.
func (r repo) connected(ctx context.Context, oids []string) (bool, error) {
	if len(oids) == 0 {
		return true, nil
	}

	in := strings.Join(oids, "\n") + "\n--not\n--all\n"

	_, err := r.run(ctx, strings.NewReader(in),
		"rev-list", "--objects", "--quiet", "--stdin")
	if err == nil {
		return true, nil
	}

	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	var ge *gitError
	if errors.As(err, &ge) && exitCode(ge.err) > 0 {
		return false, nil
	}

	return false, err
}

// commitOf peels an object to a commit. ok is false for an object that
// is not a commit and does not lead to one.
func (r repo) commitOf(ctx context.Context, oid string) (commit string, ok bool, _ error) {
	out, err := r.run(ctx, nil, "rev-parse", "--verify", "--quiet", oid+"^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}

		return "", false, nil
	}

	return strings.TrimSpace(string(out)), true, nil
}

// commitTime is the committer time of a commit, in Unix seconds.
func (r repo) commitTime(ctx context.Context, commit string) (int64, error) {
	out, err := r.run(ctx, nil, "show", "-s", "--format=%ct", commit)
	if err != nil {
		return 0, err
	}

	t, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read commit time of %s: %w", commit, err)
	}

	return t, nil
}

// isAncestor reports whether commit a is an ancestor of commit b.
func (r repo) isAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := r.run(ctx, nil, "merge-base", "--is-ancestor", a, b)
	if err == nil {
		return true, nil
	}

	var ge *gitError
	if errors.As(err, &ge) && exitCode(ge.err) == 1 {
		return false, nil
	}

	return false, err
}

// haves lists commits the repository has, for a peer to build a pack
// against: the tips of every ref, the newest commits, and older ones at
// growing distances, so that a peer whose history has diverged still
// finds a commit both sides have.
func (r repo) haves(ctx context.Context, snap *snapshot) ([]string, error) {
	const (
		window = 2048
		dense  = 16
	)

	seen := make(map[string]bool)

	var out []string

	add := func(oid string) {
		if isOID(oid) && !seen[oid] {
			seen[oid] = true
			out = append(out, oid)
		}
	}

	for _, v := range snap.refs {
		add(v)
	}

	for _, s := range snap.stash {
		add(s.oid)
	}

	if len(out) == 0 {
		return nil, nil
	}

	list, err := r.run(ctx, nil, "rev-list", "--all", "-n", strconv.Itoa(window))
	if err != nil {
		return nil, err
	}

	next := dense

	for i, oid := range strings.Fields(string(list)) {
		if i < dense || i == next {
			add(oid)
		}

		if i == next {
			next *= 2
		}
	}

	return out, nil
}

// indexPack installs a pack read from in. The pack gets a .keep file, so
// that a gc running on this machine at the same moment leaves its
// objects alone before any ref points at them; the caller removes the
// file it returns once the refs are in place.
func (r repo) indexPack(ctx context.Context, in io.Reader) (keep string, _ error) {
	out, err := r.run(ctx, in, "index-pack", "--stdin", "--fix-thin", "--keep="+keepMessage)
	if err != nil {
		return "", err
	}

	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		kind, hash, ok := strings.Cut(sc.Text(), "\t")
		if ok && kind == "keep" && isOID(hash) {
			return filepath.Join(r.gitDir, objectsDir, "pack", "pack-"+hash+".keep"), nil
		}
	}

	return "", nil
}

// keepMessage is what ladulas-sync writes into the .keep file of a pack it is
// installing. legacyKeepMessage is what psync wrote, and what a build from
// before decision BN still writes; such a keep is removed as one of ours.
const (
	keepMessage       = "ladulas-sync"
	legacyKeepMessage = "psync"
)

// removeStaleKeeps removes the .keep files ladulas-sync left on packs: with one,
// a pack is never repacked by gc.
func (r repo) removeStaleKeeps() {
	dir := filepath.Join(r.gitDir, objectsDir, "pack")

	names, err := filepath.Glob(filepath.Join(dir, "pack-*.keep"))
	if err != nil {
		return
	}

	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			continue
		}

		if msg := strings.TrimSpace(string(data)); msg == keepMessage || msg == legacyKeepMessage {
			_ = os.Remove(name)
		}
	}
}

// packObjects writes a thin pack to out with the wanted objects and
// everything reachable from them that is not reachable from the haves.
func (r repo) packObjects(ctx context.Context, wants, haves []string, out io.Writer) error {
	var in strings.Builder

	for _, w := range wants {
		in.WriteString(w + "\n")
	}

	for _, h := range haves {
		in.WriteString("^" + h + "\n")
	}

	var stderr bytes.Buffer

	args := []string{"pack-objects", "--revs", "--thin", "--stdout", "--delta-base-offset", "-q"}

	cmd := r.command(ctx, args...)
	cmd.Stdin = strings.NewReader(in.String())
	cmd.Stdout = out
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return &gitError{args: args, stderr: stderr.String(), err: err}
	}

	return nil
}

// refUpdate is one change to a ref. An empty value means the ref does
// not exist.
type refUpdate struct {
	name string
	old  string
	new  string
}

// updateRefs applies updates to regular refs in one transaction, through
// git's own locks, each guarded by the value the ref is expected to
// have. It works the same for loose and packed refs.
func (r repo) updateRefs(ctx context.Context, format string, updates []refUpdate) error {
	if len(updates) == 0 {
		return nil
	}

	zero := strings.Repeat("0", 40)
	if format == "sha256" {
		zero = strings.Repeat("0", 64)
	}

	var in strings.Builder

	in.WriteString("start\n")

	for _, u := range updates {
		old := u.old
		if old == "" {
			old = zero
		}

		if u.name == headRef {
			in.WriteString("option no-deref\n")
		}

		if u.new == "" {
			fmt.Fprintf(&in, "delete %s %s\n", u.name, old)
		} else {
			fmt.Fprintf(&in, "update %s %s %s\n", u.name, u.new, old)
		}
	}

	in.WriteString("prepare\ncommit\n")

	_, err := r.run(ctx, strings.NewReader(in.String()),
		"update-ref", "-m", "ladulas-sync: update from peer", "--stdin")

	return err
}

// setSymref points a symbolic ref at a target, or removes it when the
// target is empty.
func (r repo) setSymref(ctx context.Context, name, target string) error {
	var err error

	if target == "" {
		_, err = r.run(ctx, nil, "symbolic-ref", "-d", name)
	} else {
		_, err = r.run(ctx, nil, "symbolic-ref", "-m", "ladulas-sync: update from peer", name, target)
	}

	return err
}

// rebuildIndex resets the index to HEAD and refreshes its stat data. The
// working tree is not touched.
func (r repo) rebuildIndex(ctx context.Context) error {
	_, err := r.run(ctx, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		// An unborn branch: nothing to read.
		return nil
	}

	_, err = r.run(ctx, nil, "read-tree", headRef)
	if err != nil {
		return err
	}

	// Exits with 1 when files differ from the index, which is not an
	// error here: the working tree is file sync's business.
	_, err = r.run(ctx, nil, "update-index", "-q", "--refresh")
	if err != nil && ctx.Err() == nil && !errors.Is(err, errLocked) {
		err = nil
	}

	return err
}
