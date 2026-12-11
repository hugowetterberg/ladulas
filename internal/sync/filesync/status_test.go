package filesync_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/cli"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// historyOf lists a peer's history of a path in the project proj, newest
// first.
func historyOf(tb testing.TB, p *peer, path string) []*localv1.HistoryEntry {
	tb.Helper()

	res, err := p.Client.Status.ListHistory(tb.Context(), &localv1.ListHistoryRequest{
		FolderId: folderID, Project: "proj", Path: path,
	})
	if err != nil {
		tb.Fatal(err)
	}

	return res.GetEntries()
}

// A file one peer deletes is deleted on the others, and their history
// names the peer that deleted it, also when it reached them through a
// third machine.
func TestHistoryNamesTheDeletingPeer(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})
	c := startPeer(t, "c", filesync.Options{})

	a.write("proj/doc.txt", "hello")

	pairAll(t, a, b, c)
	converge(t, a, b, c)

	b.remove("proj/doc.txt")
	converge(t, a, b, c)

	for _, p := range []*peer{a, c} {
		h := historyOf(t, p, "doc.txt")
		if len(h) == 0 {
			t.Fatalf("%s: no history", p.Name)
		}

		del := h[0]

		if del.GetOp() != localv1.ChangeOp_CHANGE_OP_DELETE ||
			del.GetChangedBy() != b.ID() || del.GetChangedByName() != "b" {
			t.Errorf("%s: newest entry = %v, want a delete by b", p.Name, del)
		}

		if del.GetKind() != "file" {
			t.Errorf("%s: deleted kind = %q, want file", p.Name, del.GetKind())
		}

		if del.GetReceivedFrom() == "" {
			t.Errorf("%s: delete has no sender", p.Name)
		}
	}

	// c got the file from a, or from b, and so has its creation too. a
	// made the file itself, and only recorded the deletion.
	if h := historyOf(t, c, "doc.txt"); len(h) != 2 ||
		h[1].GetOp() != localv1.ChangeOp_CHANGE_OP_CREATE || h[1].GetChangedBy() != a.ID() {
		t.Errorf("c: history = %v, want a create by a, then the delete", h)
	}

	// The machine that deleted the file made the change itself, so only
	// what it received is recorded: the file's creation, by a.
	h := historyOf(t, b, "doc.txt")
	if len(h) != 1 || h[0].GetChangedBy() != a.ID() {
		t.Errorf("b: history = %v, want one entry, by a", h)
	}
}

func TestHistoryModifyAndPaging(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/one.txt", "1")
	a.write("proj/dir/two.txt", "2")

	pairAll(t, a, b)
	converge(t, a, b)

	a.write("proj/one.txt", "one, again")
	converge(t, a, b)

	h := historyOf(t, b, "one.txt")
	if len(h) != 2 || h[0].GetOp() != localv1.ChangeOp_CHANGE_OP_MODIFY ||
		h[1].GetOp() != localv1.ChangeOp_CHANGE_OP_CREATE {
		t.Fatalf("history of one.txt = %v, want a modify after a create", h)
	}

	if h[0].GetSize() != int64(len("one, again")) {
		t.Errorf("size = %d", h[0].GetSize())
	}

	// Everything below a directory, in pages.
	res, err := b.Client.Status.ListHistory(t.Context(), &localv1.ListHistoryRequest{
		FolderId: folderID, Project: "proj", Limit: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.GetEntries()) != 2 || res.GetNextPageToken() == 0 {
		t.Fatalf("first page = %v, token %d", res.GetEntries(), res.GetNextPageToken())
	}

	rest, err := b.Client.Status.ListHistory(t.Context(), &localv1.ListHistoryRequest{
		FolderId: folderID, Project: "proj", Limit: 100, PageToken: res.GetNextPageToken(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(rest.GetEntries()) == 0 || rest.GetNextPageToken() != 0 ||
		rest.GetEntries()[0].GetId() >= res.GetEntries()[1].GetId() {
		t.Errorf("second page = %v", rest)
	}

	sub, err := b.Client.Status.ListHistory(t.Context(), &localv1.ListHistoryRequest{
		FolderId: folderID, Project: "proj", Path: "dir", Prefix: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, e := range sub.GetEntries() {
		if !strings.HasPrefix(e.GetPath(), "dir") {
			t.Errorf("entry %q is not below dir", e.GetPath())
		}
	}

	if len(sub.GetEntries()) == 0 {
		t.Error("no history below dir")
	}
}

// status covers peers, projects with their activity states, demoted
// directories, conflicts and stale locks, and the CLI prints them.
func TestStatusCoversEverything(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/f.txt", "base")
	a.write("proj/vendor/dep.go", "package dep")
	a.write("other/g.txt", "g")

	pairAll(t, a, b)
	converge(t, a, b)

	// A conflict.
	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	diverge(a, b, func() {
		a.write("proj/f.txt", "edit on a")
		setMtime(t, a.path("proj/f.txt"), base)
	}, func() {
		b.write("proj/f.txt", "edit on b")
		setMtime(t, b.path("proj/f.txt"), base.Add(time.Second))
	})
	converge(t, a, b)

	// A lock git left behind, and a fresh one it holds right now.
	must(t, os.MkdirAll(a.path("proj/.git/refs/heads"), 0o755))
	a.write("proj/.git/HEAD", "ref: refs/heads/main\n")
	a.write("proj/.git/refs/heads/main.lock", "")
	a.write("proj/.git/index.lock", "")

	old := time.Now().Add(-2 * time.Hour)
	must(t, os.Chtimes(a.path("proj/.git/refs/heads/main.lock"), old, old))

	// Opting out.
	_, err := b.Client.Folders.OptOutProject(t.Context(), &localv1.OptOutProjectRequest{
		FolderId: folderID, Project: "other",
	})
	if err != nil {
		t.Fatal(err)
	}

	sa, err := a.Client.Status.GetStatus(t.Context(), &localv1.GetStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if len(sa.GetPeers()) != 1 || sa.GetPeers()[0].GetPeer().GetName() != "b" {
		t.Fatalf("a's peers = %v", sa.GetPeers())
	}

	eventually(t, "a to see b connected", func() bool {
		s, err := a.Client.Status.GetStatus(t.Context(), &localv1.GetStatusRequest{})

		return err == nil && s.GetPeers()[0].GetConnected()
	})

	if len(sa.GetStaleLocks()) != 1 ||
		sa.GetStaleLocks()[0].GetPath() != ".git/refs/heads/main.lock" ||
		sa.GetStaleLocks()[0].GetProject() != "proj" {
		t.Errorf("stale locks = %v, want only the old ref lock", sa.GetStaleLocks())
	}

	if len(sa.GetConflicts()) == 0 {
		t.Errorf("no conflict reported on a")
	}

	var proj *localv1.ProjectStatus

	for _, f := range sa.GetFolders() {
		for _, p := range f.GetProjects() {
			if p.GetName() == "proj" {
				proj = p
			}
		}
	}

	if proj == nil || proj.GetState() == localv1.ProjectState_PROJECT_STATE_UNSPECIFIED ||
		proj.GetState() == localv1.ProjectState_PROJECT_STATE_UNKNOWN {
		t.Fatalf("proj on a = %v", proj)
	}

	sb, err := b.Client.Status.GetStatus(t.Context(), &localv1.GetStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}

	states := map[string]localv1.ProjectState{}
	demoted := map[string][]*localv1.DemotedDirectory{}

	for _, f := range sb.GetFolders() {
		for _, p := range f.GetProjects() {
			states[p.GetName()] = p.GetState()
			demoted[p.GetName()] = p.GetDemoted()
		}
	}

	if states["other"] != localv1.ProjectState_PROJECT_STATE_OPTED_OUT {
		t.Errorf("b's state of other = %v, want opted out", states["other"])
	}

	// A project that was active when its vendor tree was found has it
	// demoted, with the rule that did it.
	a.write("proj/vendor/dep2.go", "package dep")
	a.scan()

	eventually(t, "vendor to be reported demoted on a", func() bool {
		s, err := a.Client.Status.GetStatus(t.Context(), &localv1.GetStatusRequest{})
		if err != nil {
			return false
		}

		for _, f := range s.GetFolders() {
			for _, p := range f.GetProjects() {
				for _, d := range p.GetDemoted() {
					if d.GetPath() == "vendor" {
						return d.GetReason() == "rule" && d.GetRule() != ""
					}
				}
			}
		}

		return false
	})

	// The CLI prints all of it.
	var out bytes.Buffer

	code := cli.Main(t.Context(), []string{
		"ladulas", "sync", "--sync-socket", a.Config.SocketPath, "status",
	}, &out, &out)
	if code != 0 {
		t.Fatalf("ladulas sync status exited %d: %s", code, out.String())
	}

	for _, want := range []string{
		"Peers", "b", "Folder shared", "proj", "demoted:", "Conflicts",
		"Stale locks", "main.lock",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status output lacks %q:\n%s", want, out.String())
		}
	}

	if strings.Contains(out.String(), "index.lock") {
		t.Errorf("a fresh lock is reported as stale:\n%s", out.String())
	}

	out.Reset()

	code = cli.Main(t.Context(), []string{
		"ladulas", "sync", "--sync-socket", a.Config.SocketPath, "history", folderID, "proj", "f.txt",
	}, &out, &out)
	if code != 0 || !strings.Contains(out.String(), "f.txt") {
		t.Errorf("ladulas sync history exited %d:\n%s", code, out.String())
	}

	_ = filepath.Join
}
