package app_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// TestFolders: parent folders are listed, added and joined, a folder
// another machine has is offered for joining, and the daemon's refusals
// come back as errors the app can show.
func TestFolders(t *testing.T) {
	targets(t, func(t *testing.T, d *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()

		folders, err := m.session.Folders(ctx)
		must(t, err)

		if len(folders) != 1 || folders[0].GetFolderId() != folderID || folders[0].GetPath() != m.root {
			t.Fatalf("folders = %v", folders)
		}

		// Add: the path is the target's.
		dir := filepath.Join(t.TempDir(), "added")
		must(t, os.MkdirAll(dir, 0o755))

		added, err := m.session.AddFolder(ctx, dir)
		must(t, err)

		if added.GetPath() != dir || added.GetFolderId() == "" {
			t.Errorf("added %v", added)
		}

		// The daemon refuses a directory Syncthing still manages, and
		// the app shows why.
		st := filepath.Join(t.TempDir(), "syncthing")
		must(t, os.MkdirAll(filepath.Join(st, ".stfolder"), 0o755))

		_, err = m.session.AddFolder(ctx, st)
		if err == nil || !strings.Contains(app.Describe(err), "syncthing still manages the folder") {
			t.Errorf("adding a Syncthing folder: %q", app.Describe(err))
		}

		_, err = m.session.AddFolder(ctx, "relative/path")
		if err == nil || !strings.Contains(app.Describe(err), "not absolute") {
			t.Errorf("adding a relative path: %v", err)
		}

		// Join: a folder the other machine has is offered.
		var other app.Target = app.Local
		if !m.session.Target().Remote() {
			other = app.Target(m.other.ID())
		}

		elsewhere := filepath.Join(t.TempDir(), "elsewhere")
		must(t, os.MkdirAll(elsewhere, 0o755))

		res, err := m.other.Client.Folders.AddFolder(ctx, &localv1.AddFolderRequest{Path: elsewhere})
		must(t, err)

		theirs := res.GetFolder()

		joinable, err := d.backend.JoinableFolders(ctx, m.session.Target())
		must(t, err)

		i := slices.IndexFunc(joinable, func(f app.SharedFolder) bool {
			return f.FolderID == theirs.GetFolderId()
		})
		if i < 0 || joinable[i].On != other || joinable[i].Name != nameOf(other, m.other) ||
			joinable[i].Path != theirs.GetPath() {
			t.Fatalf("joinable = %+v, want %s on %q", joinable, theirs.GetFolderId(), other)
		}

		if slices.ContainsFunc(joinable, func(f app.SharedFolder) bool {
			return f.FolderID == folderID || f.FolderID == added.GetFolderId()
		}) {
			t.Errorf("joinable lists a folder the target has: %+v", joinable)
		}

		// Joining creates the directory.
		mine := filepath.Join(t.TempDir(), "joined")

		joined, err := m.session.JoinFolder(ctx, theirs.GetFolderId(), mine)
		must(t, err)

		if joined.GetFolderId() != theirs.GetFolderId() || joined.GetPath() != mine {
			t.Errorf("joined %v", joined)
		}

		if _, err := os.Stat(filepath.Join(mine, ".ladulas-sync")); err != nil {
			t.Errorf("joined folder is not prepared: %v", err)
		}

		folders, err = m.session.Folders(ctx)
		must(t, err)

		if len(folders) != 3 {
			t.Errorf("folders after adding and joining = %v", folders)
		}

		_, err = m.session.JoinFolder(ctx, theirs.GetFolderId(), filepath.Join(t.TempDir(), "again"))
		if err == nil || !strings.Contains(app.Describe(err), "is already at "+mine) {
			t.Errorf("joining twice: %q", app.Describe(err))
		}

		_, err = m.session.JoinFolder(ctx, " ", mine)
		if err == nil {
			t.Error("joined without an ID")
		}
	})
}

func nameOf(t app.Target, p *peer) string {
	if !t.Remote() {
		return "This machine"
	}

	return p.name
}

// TestProjects: projects are listed with their state and every peer's,
// their conflicts are counted, and opting out asks first and moves the
// local copy to the trash.
func TestProjects(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()

		makeConflict(t, m.peer, m.other)
		m.markActive()

		find := func() app.Project {
			t.Helper()

			ps, err := m.session.Projects(ctx)
			must(t, err)

			for _, p := range ps {
				if p.FolderID == folderID && p.GetName() == project {
					return p
				}
			}

			t.Fatalf("no project %s in %v", project, ps)

			return app.Project{}
		}

		eventually(t, "the project is in sync with its conflict counted", func() bool {
			p := find()

			return p.GetOpenConflicts() == 1 &&
				slices.Equal(p.PeerStates(), []string{m.other.name + " (in sync)"})
		})

		p := find()
		if p.FolderPath != m.root || !p.Prepared || app.ProjectStateName(p.GetState()) != "active" ||
			p.NextScan(time.Now()) != "-" || !strings.HasSuffix(p.Since(time.Now()), " ago") || p.OptedOut() {
			t.Errorf("project = %+v", p)
		}

		// Declining leaves the project where it is.
		var ans answers

		err := m.session.OptOutProject(ctx, folderID, project, ans.no)
		if !errors.Is(err, app.ErrNotConfirmed) || len(ans.asked) != 1 ||
			!strings.Contains(ans.asked[0].Message, "trash") || ans.asked[0].Action != "Opt out" {
			t.Fatalf("declined opt-out: %v, asked %+v", err, ans.asked)
		}

		if _, err := os.Stat(filepath.Join(m.root, project)); err != nil {
			t.Fatalf("declining moved the project: %v", err)
		}

		must(t, m.session.OptOutProject(ctx, folderID, project, ans.yes))

		if _, err := os.Stat(filepath.Join(m.root, project)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the local copy is still there after opting out: %v", err)
		}

		if p := find(); !p.OptedOut() || app.ProjectStateName(p.GetState()) != "opted out" {
			t.Errorf("project after opting out = %v", p.GetState())
		}

		if _, ok := m.other.read("doc.txt"); !ok {
			t.Error("the other machine lost its copy")
		}

		must(t, m.session.OptInProject(ctx, folderID, project))

		if _, err := os.Stat(filepath.Join(m.root, project, "doc.txt")); err != nil {
			t.Errorf("not restored after opting in: %v", err)
		}

		if p := find(); p.OptedOut() {
			t.Error("still opted out after opting in")
		}
	})
}

// TestProjectFormatting: the columns read as ladulas sync status's do.
func TestProjectFormatting(t *testing.T) {
	cases := []struct {
		pp   *localv1.ProjectPeer
		want string
	}{
		{&localv1.ProjectPeer{}, "offline"},
		{&localv1.ProjectPeer{Connected: true}, "opted out"},
		{&localv1.ProjectPeer{Connected: true, Shares: true}, "syncing"},
		{&localv1.ProjectPeer{Connected: true, Shares: true, InSync: true}, "in sync"},
		// A current daemon reports the state, which outranks the
		// booleans: during a first scan the peer shares the project and
		// is connected, but is neither syncing nor in sync.
		{&localv1.ProjectPeer{
			Connected: true, Shares: true,
			State: localv1.ProjectPeerState_PROJECT_PEER_STATE_FIRST_SCAN,
		}, "first scan"},
		{&localv1.ProjectPeer{
			Connected: true, Shares: true, InSync: true,
			State: localv1.ProjectPeerState_PROJECT_PEER_STATE_IN_SYNC,
		}, "in sync"},
		{&localv1.ProjectPeer{State: localv1.ProjectPeerState_PROJECT_PEER_STATE_OFFLINE}, "offline"},
		{&localv1.ProjectPeer{
			Connected: true,
			State:     localv1.ProjectPeerState_PROJECT_PEER_STATE_NOT_SHARING,
		}, "opted out"},
		{&localv1.ProjectPeer{
			Connected: true, Shares: true,
			State: localv1.ProjectPeerState_PROJECT_PEER_STATE_SYNCING,
		}, "syncing"},
	}

	for _, c := range cases {
		if got := app.PeerSyncState(c.pp); got != c.want {
			t.Errorf("%v: %q, want %q", c.pp, got, c.want)
		}
	}

	for d, want := range map[time.Duration]string{
		5 * time.Second: "5s", 3 * time.Minute: "3m", 30 * time.Hour: "30h", 72 * time.Hour: "3d",
	} {
		if got := app.Age(d); got != want {
			t.Errorf("Age(%s) = %q, want %q", d, got, want)
		}
	}
}
