package scanner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
	"lukechampine.com/blake3"
)

type env struct {
	t      *testing.T
	conn   *sql.DB
	ix     *index.Index
	store  *rules.Store
	sc     *Scanner
	folder index.Folder
}

func newEnv(t *testing.T, opts ...Option) *env {
	t.Helper()

	conn, _, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "sync.db"),
		db.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	parent := t.TempDir()

	err = PrepareFolder(parent)
	if err != nil {
		t.Fatal(err)
	}

	ix := index.New(conn)

	f, err := ix.AddFolder(t.Context(), "folder-1", parent)
	if err != nil {
		t.Fatal(err)
	}

	store := rules.NewStore(conn)

	opts = append([]Option{WithByteRate(0), WithFileRate(0)}, opts...)

	return &env{
		t:      t,
		conn:   conn,
		ix:     ix,
		store:  store,
		sc:     New(ix, store, opts...),
		folder: f,
	}
}

func (e *env) path(rel string) string {
	return filepath.Join(e.folder.Path, filepath.FromSlash(rel))
}

// write writes a file, creating its directories, and backdates it so that
// the racy-timestamp rule does not force a re-hash on the next scan.
func (e *env) write(rel, content string) {
	e.t.Helper()

	p := e.path(rel)

	err := os.MkdirAll(filepath.Dir(p), 0o755)
	if err != nil {
		e.t.Fatal(err)
	}

	err = os.WriteFile(p, []byte(content), 0o644)
	if err != nil {
		e.t.Fatal(err)
	}

	e.backdate(rel)
}

func (e *env) backdate(rel string) {
	e.t.Helper()

	past := time.Now().Add(-time.Hour)

	err := os.Chtimes(e.path(rel), past, past)
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) mkdir(rel string) {
	e.t.Helper()

	err := os.MkdirAll(e.path(rel), 0o755)
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) scan(project string) *Result {
	e.t.Helper()

	return e.scanDir(project, "")
}

func (e *env) scanDir(project, dir string) *Result {
	e.t.Helper()

	res, err := e.sc.ScanDir(e.t.Context(), e.folder, project, dir)
	if err != nil {
		e.t.Fatalf("scan %s/%s: %v", project, dir, err)
	}

	return res
}

func (e *env) entries(project string) map[string]index.Entry {
	e.t.Helper()

	p, err := e.ix.Project(e.t.Context(), e.folder.ID, project)
	if err != nil {
		e.t.Fatal(err)
	}

	m, err := e.ix.Entries(e.t.Context(), p.ID)
	if err != nil {
		e.t.Fatal(err)
	}

	return m
}

func hashOf(s string) []byte {
	sum := blake3.Sum256([]byte(s))

	return sum[:]
}

func changeMap(res *Result) map[string]Op {
	m := make(map[string]Op)

	for _, c := range res.Changes {
		m[c.Path] = c.Op
	}

	return m
}

func wantChanges(t *testing.T, res *Result, want map[string]Op) {
	t.Helper()

	got := changeMap(res)
	if len(got) != len(want) {
		t.Errorf("changes = %v, want %v", got, want)

		return
	}

	for p, op := range want {
		if got[p] != op {
			t.Errorf("change of %q = %q, want %q (all: %v)", p, got[p], op, got)
		}
	}
}

func TestScanIndexesTree(t *testing.T) {
	e := newEnv(t)

	e.write("p/README.md", "hello")
	e.write("p/src/main.go", "package main")
	e.write("p/bin/run", "#!/bin/sh")
	e.mkdir("p/empty")

	err := os.Chmod(e.path("p/bin/run"), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	e.backdate("p/bin/run")

	err = os.Symlink("../README.md", e.path("p/src/link"))
	if err != nil {
		t.Fatal(err)
	}

	res := e.scan("p")

	wantChanges(t, res, map[string]Op{
		"README.md":   Created,
		"bin":         Created,
		"bin/run":     Created,
		"empty":       Created,
		"src":         Created,
		"src/link":    Created,
		"src/main.go": Created,
	})

	ents := e.entries("p")

	if got := ents["README.md"]; got.Kind != index.File ||
		string(got.Hash) != string(hashOf("hello")) || got.Exec || got.Size != 5 {
		t.Errorf("README.md entry: %+v", got)
	}

	if got := ents["bin/run"]; !got.Exec {
		t.Error("exec bit not recorded")
	}

	if got := ents["empty"]; got.Kind != index.Dir {
		t.Errorf("empty directory: %+v", got)
	}

	if got := ents["src/link"]; got.Kind != index.Symlink || got.Target != "../README.md" {
		t.Errorf("symlink entry: %+v", got)
	}

	if got := ents["README.md"]; got.IndexedNS <= got.MtimeNS {
		t.Errorf("indexed time %d is not after mtime %d", got.IndexedNS, got.MtimeNS)
	}

	// A second scan of an unchanged tree trusts every stat.
	res = e.scan("p")
	wantChanges(t, res, nil)

	if res.Hashed != 0 {
		t.Errorf("rescan hashed %d files", res.Hashed)
	}

	if res.Visited != 7 {
		t.Errorf("visited %d entries, want 7", res.Visited)
	}
}

func TestScanDetectsEdits(t *testing.T) {
	e := newEnv(t)

	e.write("p/grow.txt", "a")
	e.write("p/same.txt", "aaaa")
	e.write("p/mode.sh", "x")
	e.write("p/gone.txt", "bye")
	e.write("p/gonedir/inner.txt", "bye")
	e.write("p/becomes-dir", "file")
	e.write("p/touched.txt", "same")

	e.scan("p")

	before := e.entries("p")

	e.write("p/grow.txt", "abc")
	e.write("p/same.txt", "bbbb")

	err := os.Chmod(e.path("p/mode.sh"), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Remove(e.path("p/gone.txt"))
	if err != nil {
		t.Fatal(err)
	}

	err = os.RemoveAll(e.path("p/gonedir"))
	if err != nil {
		t.Fatal(err)
	}

	err = os.Remove(e.path("p/becomes-dir"))
	if err != nil {
		t.Fatal(err)
	}

	e.write("p/becomes-dir/x", "x")
	e.write("p/new.txt", "new")

	// Touching a file changes its stat but not its content.
	now := time.Now()

	err = os.Chtimes(e.path("p/touched.txt"), now, now)
	if err != nil {
		t.Fatal(err)
	}

	res := e.scan("p")

	wantChanges(t, res, map[string]Op{
		"grow.txt":          Modified,
		"same.txt":          Modified,
		"mode.sh":           Modified,
		"gone.txt":          Deleted,
		"gonedir":           Deleted,
		"gonedir/inner.txt": Deleted,
		"becomes-dir":       Modified,
		"becomes-dir/x":     Created,
		"new.txt":           Created,
	})

	after := e.entries("p")

	if !after["gone.txt"].Deleted || after["gone.txt"].Hash != nil {
		t.Errorf("no tombstone for gone.txt: %+v", after["gone.txt"])
	}

	if after["becomes-dir"].Kind != index.Dir {
		t.Error("file replaced by a directory not recorded as a directory")
	}

	if after["touched.txt"].Seq != before["touched.txt"].Seq {
		t.Error("a stat-only change bumped the sequence number")
	}

	if after["touched.txt"].MtimeNS == before["touched.txt"].MtimeNS {
		t.Error("the new stat of a touched file was not recorded")
	}

	if after["same.txt"].Seq <= before["same.txt"].Seq {
		t.Error("a content change did not bump the sequence number")
	}

	// Recreating a deleted file is a create.
	e.write("p/gone.txt", "back")

	res = e.scan("p")
	wantChanges(t, res, map[string]Op{"gone.txt": Created})
}

// TestRacySameSizeEdit simulates a same-size edit within one timestamp
// tick: the stat the index holds is exactly the file's stat, but the
// content differs. Only the racy-timestamp rule can catch it.
func TestRacySameSizeEdit(t *testing.T) {
	for _, racy := range []bool{true, false} {
		name := "racy"
		if !racy {
			name = "settled"
		}

		t.Run(name, func(t *testing.T) {
			e := newEnv(t)

			e.write("p/f.txt", "aaaa")
			e.scan("p")

			// The same-size edit, with the mtime put back.
			info, err := os.Stat(e.path("p/f.txt"))
			if err != nil {
				t.Fatal(err)
			}

			err = os.WriteFile(e.path("p/f.txt"), []byte("bbbb"), 0o644)
			if err != nil {
				t.Fatal(err)
			}

			err = os.Chtimes(e.path("p/f.txt"), info.ModTime(), info.ModTime())
			if err != nil {
				t.Fatal(err)
			}

			// On a filesystem with coarse timestamps the ctime would
			// not have moved either, so give the index row the new
			// stat, as if it had been recorded after the edit.
			info, err = os.Lstat(e.path("p/f.txt"))
			if err != nil {
				t.Fatal(err)
			}

			st := statOf(info)

			indexed := st.mtimeNS // the row was written in the same tick
			if !racy {
				indexed = st.mtimeNS + 1
			}

			_, err = e.conn.ExecContext(t.Context(), `
UPDATE entry SET size = ?, mtime_ns = ?, ctime_ns = ?, inode = ?, indexed_ns = ?
WHERE path = 'f.txt'`, st.size, st.mtimeNS, st.ctimeNS, int64(st.inode), indexed)
			if err != nil {
				t.Fatal(err)
			}

			res := e.scan("p")

			got := e.entries("p")["f.txt"]

			if racy {
				wantChanges(t, res, map[string]Op{"f.txt": Modified})

				if string(got.Hash) != string(hashOf("bbbb")) {
					t.Error("same-size edit within a tick not detected")
				}

				// The row is now settled: the next scan trusts it.
				res = e.scan("p")
				if res.Hashed != 0 {
					t.Errorf("settled file hashed again (%d)", res.Hashed)
				}
			} else if res.Hashed != 0 {
				// A row written after the mtime tick is trusted, which
				// is what keeps the scan cheap.
				t.Errorf("trusted stat was hashed (%d)", res.Hashed)
			}
		})
	}
}

func TestTrustStat(t *testing.T) {
	e := index.Entry{
		Kind: index.File, Size: 4, MtimeNS: 100, CtimeNS: 100, Inode: 7,
		IndexedNS: 200,
	}
	st := fileStat{size: 4, mtimeNS: 100, ctimeNS: 100, inode: 7, mode: 0o644}

	if !trustStat(e, st) {
		t.Error("identical settled stat not trusted")
	}

	for name, mod := range map[string]func(*fileStat, *index.Entry){
		"size":   func(s *fileStat, _ *index.Entry) { s.size = 5 },
		"mtime":  func(s *fileStat, _ *index.Entry) { s.mtimeNS = 101 },
		"ctime":  func(s *fileStat, _ *index.Entry) { s.ctimeNS = 101 },
		"inode":  func(s *fileStat, _ *index.Entry) { s.inode = 8 },
		"exec":   func(s *fileStat, _ *index.Entry) { s.mode = 0o755 },
		"racy":   func(_ *fileStat, e *index.Entry) { e.IndexedNS = 100 },
		"kind":   func(_ *fileStat, e *index.Entry) { e.Kind = index.Symlink },
		"delete": func(_ *fileStat, e *index.Entry) { e.Deleted = true },
	} {
		s2, e2 := st, e
		mod(&s2, &e2)

		if trustStat(e2, s2) {
			t.Errorf("stat trusted despite a different %s", name)
		}
	}
}

func TestScanRules(t *testing.T) {
	e := newEnv(t, WithDataFileThreshold(3))
	ctx := t.Context()

	e.write("p/node_modules/x/index.js", "x")
	e.write("p/web/node_modules/y.js", "y")
	e.write("p/.venv/bin/python", "py")
	e.write("p/notes.sync-conflict-20240101-000000-ABC.md", "c")
	e.write("p/.stignore", "s")
	e.write("p/debug.log", "log")
	e.write("p/keep.txt", "keep")
	e.write("p/vendor/lib.go", "lib")
	e.write("p/vendor/deep/x.go", "x")
	e.write("p/data/a.json", "1")
	e.write("p/data/b.json", "1")
	e.write("p/data/c.yaml", "1")
	e.write("p/data/d.CSV", "1")
	e.write("q/node_modules/z.js", "z")

	_, err := e.store.Add(ctx, rules.Ignore, rules.Global(), "*.log")
	if err != nil {
		t.Fatal(err)
	}

	_, err = e.store.Add(ctx, rules.Ignore,
		rules.ProjectScope(e.folder.FolderID, "q"), "!node_modules/")
	if err != nil {
		t.Fatal(err)
	}

	res := e.scan("p")
	ents := e.entries("p")

	for _, p := range []string{
		"node_modules", "node_modules/x/index.js", "web/node_modules",
		".venv", "notes.sync-conflict-20240101-000000-ABC.md", ".stignore",
		"debug.log",
	} {
		if _, ok := ents[p]; ok {
			t.Errorf("ignored path %q was indexed", p)
		}
	}

	for _, p := range []string{"keep.txt", "web", "vendor/lib.go", "data/a.json"} {
		if _, ok := ents[p]; !ok {
			t.Errorf("path %q was not indexed", p)
		}
	}

	slices.SortFunc(res.Demoted, func(a, b Demotion) int {
		return compareStrings(a.Path, b.Path)
	})

	if len(res.Demoted) != 2 ||
		res.Demoted[0].Path != "data" || res.Demoted[0].Reason != DemotedByDataFiles ||
		res.Demoted[0].DataFiles != 4 ||
		res.Demoted[1].Path != "vendor" || res.Demoted[1].Reason != DemotedByRule {
		t.Errorf("demoted = %+v", res.Demoted)
	}

	// The project tier re-includes a dependency tree for q only.
	e.scan("q")

	if _, ok := e.entries("q")["node_modules/z.js"]; !ok {
		t.Error("project rule did not re-include node_modules")
	}

	// A rule that starts matching indexed files untracks them and leaves
	// them on disk.
	_, err = e.store.Add(ctx, rules.Ignore,
		rules.ParentFolder(e.folder.FolderID), "keep.txt")
	if err != nil {
		t.Fatal(err)
	}

	_, err = e.store.Add(ctx, rules.Ignore,
		rules.ProjectScope(e.folder.FolderID, "p"), "vendor/")
	if err != nil {
		t.Fatal(err)
	}

	res = e.scan("p")
	wantChanges(t, res, nil)

	slices.Sort(res.Untracked)

	want := []string{"keep.txt", "vendor", "vendor/deep", "vendor/deep/x.go", "vendor/lib.go"}
	if !slices.Equal(res.Untracked, want) {
		t.Errorf("untracked = %v, want %v", res.Untracked, want)
	}

	ents = e.entries("p")

	if _, ok := ents["keep.txt"]; ok {
		t.Error("newly ignored file still in the index")
	}

	_, err = os.Stat(e.path("p/keep.txt"))
	if err != nil {
		t.Errorf("newly ignored file was touched on disk: %v", err)
	}
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}

	return 0
}

func TestScanRejectsUnsafePaths(t *testing.T) {
	e := newEnv(t)

	// .GIT and .git below are one directory on a volume that folds names;
	// pathsafe's own tests cover the variants there.
	if foldsNames(t, e.path("")) {
		t.Skip("this volume folds names, as a Mac's does")
	}

	e.write("p/ok.txt", "ok")
	e.write("p/.GIT/hooks/pre-commit", "evil")
	e.write("p/sub/.Git/config", "evil")
	e.write("p/.gi\u200ct/config", "evil")
	e.write("p/bad\xffname", "evil")
	e.write("p/.git/config", "fine")

	err := unix.Mkfifo(e.path("p/fifo"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	err = unix.Mknod(e.path("p/sock"), unix.S_IFSOCK|0o644, 0)
	if err != nil {
		t.Fatal(err)
	}

	// A symlink pointing out of the tree is indexed as a link, and never
	// followed.
	outside := t.TempDir()

	err = os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Symlink(outside, e.path("p/escape"))
	if err != nil {
		t.Fatal(err)
	}

	res := e.scan("p")
	ents := e.entries("p")

	reasons := map[string]error{
		".GIT":        pathsafe.ErrGitVariant,
		"sub/.Git":    pathsafe.ErrGitVariant,
		".gi\u200ct":  pathsafe.ErrGitVariant,
		"bad\xffname": pathsafe.ErrInvalidUTF8,
		"fifo":        pathsafe.ErrNotRegular,
		"sock":        pathsafe.ErrNotRegular,
	}

	got := make(map[string]error)
	for _, r := range res.Rejected {
		got[r.Path] = r.Err
	}

	for p, reason := range reasons {
		if !errors.Is(got[p], reason) {
			t.Errorf("rejection of %q = %v, want %v", p, got[p], reason)
		}

		if _, ok := ents[p]; ok {
			t.Errorf("rejected path %q was indexed", p)
		}
	}

	if len(got) != len(reasons) {
		t.Errorf("rejected %v", got)
	}

	for p := range ents {
		if p == ".GIT/hooks" || p == ".GIT/hooks/pre-commit" || p == "sub/.Git/config" ||
			p == "escape/secret" {
			t.Errorf("path under a rejected or symlinked directory indexed: %q", p)
		}
	}

	for _, p := range []string{"ok.txt", ".git/config", "sub", "escape"} {
		if _, ok := ents[p]; !ok {
			t.Errorf("%q not indexed", p)
		}
	}

	if ents["escape"].Kind != index.Symlink || ents["escape"].Target != outside {
		t.Errorf("escape symlink: %+v", ents["escape"])
	}

	// Unsafe project names and directories are refused before any I/O.
	for _, name := range []string{"..", ".ladulas-sync", "a/b", "", ".GIT"} {
		_, err := e.sc.ScanProject(t.Context(), e.folder, name)
		if !errors.Is(err, pathsafe.ErrUnsafe) {
			t.Errorf("ScanProject(%q) = %v, want ErrUnsafe", name, err)
		}
	}

	for _, dir := range []string{"../x", "/etc", "a/../../b", "x\x00"} {
		_, err := e.sc.ScanDir(t.Context(), e.folder, "p", dir)
		if !errors.Is(err, pathsafe.ErrUnsafe) {
			t.Errorf("ScanDir(%q) = %v, want ErrUnsafe", dir, err)
		}
	}

	// A project that is a symlink is not followed.
	err = os.Symlink(outside, e.path("linked"))
	if err != nil {
		t.Fatal(err)
	}

	_, err = e.sc.ScanProject(t.Context(), e.folder, "linked")
	if !errors.Is(err, ErrNotProject) {
		t.Errorf("symlinked project: %v", err)
	}
}

func TestScanRecordsCollisions(t *testing.T) {
	e := newEnv(t)

	// Two names that differ only in case are one file on a volume that
	// folds them, so there is nothing to collide there.
	if foldsNames(t, e.path("")) {
		t.Skip("this volume folds names, as a Mac's does")
	}

	e.write("p/README.md", "a")
	e.write("p/readme.md", "b")
	e.write("p/café.txt", "nfc")
	e.write("p/café.txt", "nfd")
	e.write("p/other.txt", "c")

	res := e.scan("p")

	ents := e.entries("p")
	for _, p := range []string{"README.md", "readme.md", "café.txt", "café.txt"} {
		if _, ok := ents[p]; !ok {
			t.Errorf("%q not indexed", p)
		}
	}

	if len(res.Collisions) != 2 {
		t.Fatalf("collisions = %q", res.Collisions)
	}

	for _, group := range res.Collisions {
		if len(group) != 2 {
			t.Errorf("collision group %q", group)
		}
	}
}

func TestScanFolder(t *testing.T) {
	e := newEnv(t)

	e.write("alpha/a.txt", "a")
	e.write("beta/b.txt", "b")
	e.write("loose.txt", "a file of the root project")
	e.write(".stfolder/x", "")
	e.write(".stversions/x", "")
	e.write(".GIT/x", "")
	e.write(".git/HEAD", "the parent folder's own repository")

	// A loose symlink is the root project's too, also one to a project.
	err := os.Symlink("alpha", e.path("to-alpha"))
	if err != nil {
		t.Fatal(err)
	}

	res, err := e.sc.ScanFolder(t.Context(), e.folder)
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, p := range res.Projects {
		names = append(names, p.Project)
	}

	if !slices.Equal(names, []string{".", "alpha", "beta"}) {
		t.Errorf("projects = %v", names)
	}

	// The root project holds the loose file and the symlink, and nothing
	// else: no project, no reserved name, no .git.
	wantChanges(t, res.Projects[0], map[string]Op{"loose.txt": Created, "to-alpha": Created})

	if len(res.Rejected) != 1 || res.Rejected[0].Path != ".GIT" {
		t.Errorf("rejected = %+v", res.Rejected)
	}

	// .ladulas-sync is created mode 0700 and the clock file lives in it.
	info, err := os.Stat(e.path(pathsafe.StateDir))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf(".ladulas-sync: %v %v", info, err)
	}

	// A project that disappears is scanned once more, into tombstones.
	err = os.RemoveAll(e.path("beta"))
	if err != nil {
		t.Fatal(err)
	}

	res, err = e.sc.ScanFolder(t.Context(), e.folder)
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Projects) != 3 {
		t.Fatalf("projects = %+v", res.Projects)
	}

	wantChanges(t, res.Projects[2], map[string]Op{"b.txt": Deleted})

	// A folder without .ladulas-sync, an unmounted disk perhaps, is refused
	// rather than turned into tombstones.
	err = os.RemoveAll(e.path(pathsafe.StateDir))
	if err != nil {
		t.Fatal(err)
	}

	_, err = e.sc.ScanFolder(t.Context(), e.folder)
	if !errors.Is(err, ErrFolderNotPrepared) {
		t.Errorf("unprepared folder: %v", err)
	}

	_, err = e.sc.ScanProject(t.Context(), e.folder, "alpha")
	if !errors.Is(err, ErrFolderNotPrepared) {
		t.Errorf("project in unprepared folder: %v", err)
	}
}

func TestPrepareFolderTightensMode(t *testing.T) {
	parent := t.TempDir()

	err := os.Mkdir(filepath.Join(parent, ".ladulas-sync"), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = PrepareFolder(parent)
	if err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(parent, ".ladulas-sync"))
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o700 {
		t.Errorf(".ladulas-sync mode %v", info.Mode().Perm())
	}
}

// TestLegacyStateDir: a folder that still has psync's state directory is
// scanned from it, and keeps it, until MoveLegacyStateDir renames it; the
// rename never merges into a directory already there (decision BN).
func TestLegacyStateDir(t *testing.T) {
	e := newEnv(t)

	e.write("alpha/a.txt", "a")

	err := os.Rename(e.path(pathsafe.StateDir), e.path(pathsafe.LegacyStateDir))
	if err != nil {
		t.Fatal(err)
	}

	res, err := e.sc.ScanFolder(t.Context(), e.folder)
	if err != nil {
		t.Fatalf("scan from psync's directory: %v", err)
	}

	if len(res.Projects) != 2 || res.Projects[1].Project != "alpha" {
		t.Errorf("projects = %+v", res.Projects)
	}

	_, err = os.Stat(e.path(pathsafe.LegacyStateDir + "/" + clockFile))
	if err != nil {
		t.Errorf("clock not in psync's directory: %v", err)
	}

	err = PrepareFolder(e.folder.Path)
	if err != nil {
		t.Fatal(err)
	}

	_, err = os.Lstat(e.path(pathsafe.StateDir))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("PrepareFolder made a second state directory: %v", err)
	}

	moved, err := MoveLegacyStateDir(e.folder.Path)
	if err != nil || moved != StateDirMoved {
		t.Fatalf("move: %v, %v", moved, err)
	}

	_, err = os.Stat(e.path(pathsafe.StateDir + "/" + clockFile))
	if err != nil {
		t.Errorf("clock did not move with the directory: %v", err)
	}

	moved, err = MoveLegacyStateDir(e.folder.Path)
	if err != nil || moved != StateDirCurrent {
		t.Errorf("second move: %v, %v", moved, err)
	}

	// Both there: nothing is changed, and the new name is used.
	e.write(pathsafe.LegacyStateDir+"/trash/x", "kept")

	moved, err = MoveLegacyStateDir(e.folder.Path)
	if err != nil || moved != StateDirBoth {
		t.Errorf("move with both: %v, %v", moved, err)
	}

	if got := pathsafe.FolderStateDir(e.folder.Path); got != pathsafe.StateDir {
		t.Errorf("state directory with both = %q", got)
	}

	_, err = os.Stat(e.path(pathsafe.LegacyStateDir + "/trash/x"))
	if err != nil {
		t.Errorf("psync's directory was touched: %v", err)
	}

	// A file under the new name is in the way: nothing is renamed, and
	// psync's directory goes on being the one used.
	if err := os.RemoveAll(e.path(pathsafe.StateDir)); err != nil {
		t.Fatal(err)
	}

	e.write(pathsafe.StateDir, "not a directory")

	moved, err = MoveLegacyStateDir(e.folder.Path)
	if err == nil || moved != StateDirCurrent {
		t.Errorf("move with a file in the way: %v, %v", moved, err)
	}

	if got := pathsafe.FolderStateDir(e.folder.Path); got != pathsafe.LegacyStateDir {
		t.Errorf("state directory with a file in the way = %q", got)
	}

	// Neither name, as on an unmounted disk: nothing to do, and said.
	moved, err = MoveLegacyStateDir(t.TempDir())
	if err != nil || moved != StateDirAbsent {
		t.Errorf("move with neither: %v, %v", moved, err)
	}
}

func TestUnreadableDirectoryKeepsEntries(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}

	e := newEnv(t)

	e.write("p/locked/a.txt", "a")
	e.write("p/open.txt", "o")
	e.scan("p")

	err := os.Chmod(e.path("p/locked"), 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(e.path("p/locked"), 0o755) })

	res := e.scan("p")
	wantChanges(t, res, nil)

	if len(res.Errors) != 1 || res.Errors[0].Path != "locked" {
		t.Errorf("errors = %+v", res.Errors)
	}

	if e.entries("p")["locked/a.txt"].Deleted {
		t.Error("an unreadable directory's contents became tombstones")
	}
}

func TestScanDirSubtree(t *testing.T) {
	e := newEnv(t)

	e.write("p/a/x.txt", "x")
	e.write("p/ab.txt", "ab")
	e.write("p/b/y.txt", "y")
	e.scan("p")

	e.write("p/a/new.txt", "n")

	err := os.Remove(e.path("p/a/x.txt"))
	if err != nil {
		t.Fatal(err)
	}

	err = os.Remove(e.path("p/b/y.txt"))
	if err != nil {
		t.Fatal(err)
	}

	err = os.Remove(e.path("p/ab.txt"))
	if err != nil {
		t.Fatal(err)
	}

	res := e.scanDir("p", "a")
	wantChanges(t, res, map[string]Op{"a/new.txt": Created, "a/x.txt": Deleted})

	// A subtree that went away entirely.
	err = os.RemoveAll(e.path("p/b"))
	if err != nil {
		t.Fatal(err)
	}

	res = e.scanDir("p", "b")
	wantChanges(t, res, map[string]Op{"b": Deleted, "b/y.txt": Deleted})

	// A subtree reached through a symlink is not followed.
	e.write("p/real/z.txt", "z")
	e.scan("p")

	err = os.Symlink("real", e.path("p/link"))
	if err != nil {
		t.Fatal(err)
	}

	res = e.scanDir("p", "link/z.txt")
	if res.Visited != 0 || len(res.Changes) != 0 {
		t.Errorf("scanned through a symlink: %+v", res)
	}

	// A subtree inside an ignored directory is not scanned.
	e.write("p/node_modules/m.js", "m")

	res = e.scanDir("p", "node_modules/sub")
	if res.Visited != 0 {
		t.Errorf("visited %d entries in an ignored directory", res.Visited)
	}
}

func TestScanRateLimit(t *testing.T) {
	e := newEnv(t, WithByteRate(1<<20))

	big := make([]byte, 2<<20)
	e.write("p/big.bin", string(big))

	start := time.Now()
	res := e.scan("p")
	elapsed := time.Since(start)

	if res.HashedBytes != 2<<20 {
		t.Fatalf("hashed %d bytes", res.HashedBytes)
	}

	// The first second's worth is the burst; the rest waits.
	if elapsed < 800*time.Millisecond {
		t.Errorf("2 MiB at 1 MiB/s took %v", elapsed)
	}
}

func TestScanFileRateLimit(t *testing.T) {
	e := newEnv(t, WithFileRate(20))

	for i := range 30 {
		e.write("p/f"+string(rune('a'+i%26))+string(rune('a'+i/26)), "x")
	}

	start := time.Now()

	e.scan("p")

	if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
		t.Errorf("30 entries at 20/s took %v", elapsed)
	}
}

func TestScanCancelled(t *testing.T) {
	e := newEnv(t)

	e.write("p/a.txt", "a")
	e.scan("p")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := e.sc.ScanProject(ctx, e.folder, "p")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled scan: %v", err)
	}

	if e.entries("p")["a.txt"].Deleted {
		t.Error("a cancelled scan wrote tombstones")
	}
}

// The first scan of a parent folder is held to the first-scan limits,
// unlimited by default; every other scan to the scanner's.
func TestFirstScanIsNotThrottled(t *testing.T) {
	const rate = 2 << 20

	e := newEnv(t, WithByteRate(rate))

	data := make([]byte, 6<<20)
	for i := range data {
		data[i] = byte(i * 7)
	}

	e.write("p1/big.bin", string(data))

	var (
		hashed   atomic.Int64
		total    int
		projects []string
	)

	start := time.Now()

	res, err := e.sc.ScanFolderWith(t.Context(), e.folder, FolderScan{
		First:   true,
		OnStart: func(n int) { total = n },
		OnProject: func(name string, r *Result, err error) {
			if err != nil || r == nil {
				t.Errorf("%s: %v", name, err)
			}

			projects = append(projects, name)
		},
		Hashed: &hashed,
	})
	if err != nil {
		t.Fatal(err)
	}

	if d := time.Since(start); d > time.Second {
		t.Errorf("the first scan took %v; at the scanner's %d B/s it would take 2.5 s", d, rate)
	}

	if total != 2 || !slices.Equal(projects, []string{".", "p1"}) || len(res.Projects) != 2 {
		t.Errorf("total %d, projects %v, result %+v", total, projects, res)
	}

	if hashed.Load() != int64(len(data)) {
		t.Errorf("hashed %d bytes, want %d", hashed.Load(), len(data))
	}

	// Another project, scanned as usual: the limit holds. The burst
	// covers the first second's worth.
	e.write("p2/big.bin", string(data))

	start = time.Now()

	_, err = e.sc.ScanProject(t.Context(), e.folder, "p2")
	if err != nil {
		t.Fatal(err)
	}

	if d := time.Since(start); d < 1500*time.Millisecond {
		t.Errorf("a later scan took %v; the byte rate should hold it to about 2 s", d)
	}
}

// The entry rate is lifted for a first scan too.
func TestFirstScanIsNotThrottledByEntries(t *testing.T) {
	const rate = 500

	e := newEnv(t, WithFileRate(rate))

	for i := range 3 * rate {
		e.write(fmt.Sprintf("p1/f%04d", i), "x")
	}

	start := time.Now()

	_, err := e.sc.ScanFolderWith(t.Context(), e.folder, FolderScan{First: true})
	if err != nil {
		t.Fatal(err)
	}

	if d := time.Since(start); d > time.Second {
		t.Errorf("the first scan took %v; at %d entries/s it would take 2 s", d, rate)
	}

	for i := range 3 * rate {
		e.write(fmt.Sprintf("p2/f%04d", i), "x")
	}

	start = time.Now()

	_, err = e.sc.ScanProject(t.Context(), e.folder, "p2")
	if err != nil {
		t.Fatal(err)
	}

	if d := time.Since(start); d < 1500*time.Millisecond {
		t.Errorf("a later scan took %v; the entry rate should hold it to about 2 s", d)
	}
}

// A peer's change applied to the index while a scan runs is not
// overwritten with what the scan saw before it: the scan's write of the
// path is dropped, and the scan made again finds the tree and the index
// agreeing. Without that, the scan would give the applied content a new
// sequence number, which the engine takes for a local change and gives a
// version of this machine's.
func TestScanDoesNotOverwriteAnApplyMadeMeanwhile(t *testing.T) {
	// Ten files to hash at ten a second hold the scan open for about a
	// second before it reaches z.txt.
	e := newEnv(t, WithFileRate(10))

	names := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	for _, n := range names {
		e.write("proj/"+n+".txt", "first")
	}

	e.write("proj/z.txt", "first")
	e.scan("proj")

	for _, n := range names {
		e.write("proj/"+n+".txt", "second, longer")
	}

	project, err := e.ix.Project(t.Context(), e.folder.ID, "proj")
	if err != nil {
		t.Fatal(err)
	}

	applied := make(chan int64, 1)

	go func() {
		time.Sleep(150 * time.Millisecond)

		// What an apply does: the new content in place, then the index
		// row for it.
		e.write("proj/z.txt", "from a peer")

		info, err := os.Lstat(e.path("proj/z.txt"))
		if err != nil {
			t.Error(err)
			close(applied)

			return
		}

		st := statOf(info)

		changes := []index.Change{{
			Entry: index.Entry{
				Path: "z.txt", Kind: index.File, Hash: hashOf("from a peer"),
				Size: st.size, MtimeNS: st.mtimeNS, CtimeNS: st.ctimeNS,
				Inode: st.inode, Dev: st.dev, IndexedNS: time.Now().UnixNano(),
			},
			ContentChanged: true,
		}}

		err = e.ix.Apply(context.Background(), project.ID, changes)
		if err != nil {
			t.Error(err)
			close(applied)

			return
		}

		applied <- changes[0].Entry.Seq
	}()

	res := e.scan("proj")

	seq, ok := <-applied
	if !ok {
		return
	}

	if op, found := changeMap(res)["z.txt"]; found {
		t.Errorf("the scan reported the applied file as a local change: %s", op)
	}

	got := e.entries("proj")["z.txt"]
	if got.Seq != seq || string(got.Hash) != string(hashOf("from a peer")) {
		t.Errorf("z.txt = seq %d, want the apply's %d", got.Seq, seq)
	}
}

// A name a Mac application wrote decomposed is indexed composed, and the
// entry on disk takes that spelling too, so that a peer is never sent it
// (decision BZ). Anywhere a name is its bytes, it is left as it was written.
func TestScanComposesDecomposedNames(t *testing.T) {
	e := newEnv(t)

	file := norm.NFD.String("Borås.png")
	dir := norm.NFD.String("Göteborg")

	e.write("p/"+file, "x")
	e.write("p/"+dir+"/a", "y")

	res := e.scan("p")

	if runtime.GOOS != "darwin" || !foldsNames(t, e.path("")) {
		wantChanges(t, res, map[string]Op{
			file:       Created,
			dir:        Created,
			dir + "/a": Created,
		})

		return
	}

	wantChanges(t, res, map[string]Op{
		"Borås.png":  Created,
		"Göteborg":   Created,
		"Göteborg/a": Created,
	})

	names, err := os.ReadDir(e.path("p"))
	if err != nil {
		t.Fatal(err)
	}

	for _, de := range names {
		if !norm.NFC.IsNormalString(de.Name()) {
			t.Errorf("%q is still spelled decomposed on disk", de.Name())
		}
	}

	// Nothing is left to rename, and nothing changed.
	wantChanges(t, e.scan("p"), map[string]Op{})
}

// foldsNames reports whether the volume holding dir treats names that differ
// only in case as one.
func foldsNames(t *testing.T, dir string) bool {
	t.Helper()

	probe := filepath.Join(dir, "Fold-Probe")

	err := os.WriteFile(probe, nil, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = os.Remove(probe) }()

	_, err = os.Stat(filepath.Join(dir, "fold-probe"))

	return err == nil
}
