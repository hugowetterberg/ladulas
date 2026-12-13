package filesync_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	connectrpc "connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
	"github.com/hugowetterberg/ladulas/pkg/replica"
	"lukechampine.com/blake3"
)

// replicaPaths lists what a replica holds of a project.
func replicaPaths(tb testing.TB, r *replica.Replica, project string) []string {
	tb.Helper()

	files, err := r.Files(tb.Context(), folderID, project)
	if err != nil {
		tb.Fatal(err)
	}

	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}

	return out
}

// runReplica syncs r from a phone until the test ends or stop is called.
func runReplica(tb testing.TB, r *replica.Replica, phone *daemontest.Phone) (stop func()) {
	tb.Helper()

	ctx, cancel := context.WithCancel(tb.Context())
	done := make(chan struct{})

	go func() {
		defer close(done)

		for ctx.Err() == nil {
			err := r.Sync(ctx, phone.Call)
			if err != nil && ctx.Err() == nil {
				tb.Logf("replica sync: %v", err)

				time.Sleep(50 * time.Millisecond)
			}
		}
	}()

	stop = func() {
		cancel()
		<-done
	}

	tb.Cleanup(stop)

	return stop
}

// A phone takes a trusted machine's markdown by default and a project in
// full when it asks, never anything under .git, and follows deletions;
// switching full off removes what the patterns do not match.
func TestReplicaTakesWhatItsFilterMatches(t *testing.T) {
	t.Parallel()

	a := startPeer(t, "a", filesync.Options{})

	big := strings.Repeat("0123456789abcdef", 300)

	a.write("docs/README.md", "# docs\n")
	a.write("docs/guide/deep.md", "deep\n")
	a.write("docs/main.go", "package main\n")
	a.write("docs/blob.bin", big)
	a.write("docs/.git/config", "[core]\n")
	// A loose file of the parent folder: the root project, which a
	// replica is never sent (its name would end the stream).
	a.write("TOP.md", "loose\n")
	a.scan()

	phone := daemontest.PairPhone(t, a.Instance, "phone")

	r, err := replica.Open(t.Context(), replica.Options{
		Dir: t.TempDir(), SmallFileLimit: 1024, FetchTimeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = r.Close() })

	stop := runReplica(t, r, phone)

	want := []string{"README.md", "guide/deep.md"}

	eventually(t, "the markdown on the phone", func() bool {
		return slices.Equal(replicaPaths(t, r, "docs"), want)
	})

	got, err := r.Read(t.Context(), folderID, "docs", "guide/deep.md")
	if err != nil || string(got) != "deep\n" {
		t.Fatalf("read deep.md: %q, %v", got, err)
	}

	projects, err := r.Projects(t.Context())
	if err != nil || len(projects) != 1 || projects[0].FolderLabel != "tree-a" {
		t.Fatalf("projects: %+v, %v", projects, err)
	}

	a.remove("docs/README.md")
	a.write("docs/NEW.md", "new\n")
	a.scan()

	eventually(t, "the deletion and the new file on the phone", func() bool {
		return slices.Equal(replicaPaths(t, r, "docs"), []string{"NEW.md", "guide/deep.md"})
	})

	// Full sync applies from the next stream.
	stop()

	err = r.SetFull(t.Context(), folderID, "docs", true)
	if err != nil {
		t.Fatal(err)
	}

	runReplica(t, r, phone)

	eventually(t, "the whole project on the phone", func() bool {
		return slices.Equal(replicaPaths(t, r, "docs"),
			[]string{"NEW.md", "blob.bin", "guide/deep.md", "main.go"})
	})

	// blob.bin is over the lowered whole-file limit, so it came in ranges.
	got, err = r.Read(t.Context(), folderID, "docs", "blob.bin")
	if err != nil || string(got) != big {
		t.Fatalf("read blob.bin: %d bytes, %v", len(got), err)
	}

	err = r.SetFull(t.Context(), folderID, "docs", false)
	if err != nil {
		t.Fatal(err)
	}

	if got := replicaPaths(t, r, "docs"); !slices.Equal(got, []string{"NEW.md", "guide/deep.md"}) {
		t.Fatalf("after full was switched off: %v", got)
	}
}

// A replica that announces an index loses its stream: a phone receives and
// never sends, so nothing it says is applied on a trusted machine.
func TestReplicaMaySendNoIndex(t *testing.T) {
	t.Parallel()

	a := startPeer(t, "a", filesync.Options{})

	a.write("docs/README.md", "# docs\n")
	a.scan()

	phone := daemontest.PairPhone(t, a.Instance, "phone")

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	var err error

	// Until the engine has seen the pairing and finished its first scan
	// it turns a stream away, or closes it to open it again with a new
	// hello; neither is the refusal.
	for ctx.Err() == nil && (err == nil || !strings.Contains(err.Error(), "replica")) {
		err = sendIndexAsReplica(ctx, phone)
		time.Sleep(20 * time.Millisecond)
	}

	if connectrpc.CodeOf(err) != connectrpc.CodeAborted || !strings.Contains(err.Error(), "replica") {
		t.Fatalf("a replica's index update: want the stream aborted, got %v", err)
	}

	if errors.Is(err, context.DeadlineExceeded) || a.exists("docs/planted.md") {
		t.Fatal("the replica's index was taken")
	}
}

// sendIndexAsReplica opens a stream as a replica and announces an index on
// it, returning how the stream ended.
func sendIndexAsReplica(ctx context.Context, phone *daemontest.Phone) error {
	return phone.Call(ctx, false, func(ctx context.Context, hc *http.Client, base string) error {
		st, err := peerv1connect.NewSyncServiceClient(hc, base).Sync(ctx)
		if err != nil {
			return err
		}

		defer func() { _ = st.CloseResponse() }()

		theirs, err := st.Receive()
		if err != nil {
			return err
		}

		folders := []*peerv1.FolderState{{FolderId: folderID}}
		for _, f := range theirs.GetMessage().GetHello().GetFolders() {
			if f.GetFolderId() == folderID {
				folders = []*peerv1.FolderState{f}
			}
		}

		for _, m := range []*peerv1.SyncMessage{
			{Message: &peerv1.SyncMessage_Hello{Hello: &peerv1.SyncHello{
				IndexId: "phone-index", Folders: folders, Replica: &peerv1.Replica{},
			}}},
			{Message: &peerv1.SyncMessage_IndexUpdate{IndexUpdate: &peerv1.IndexUpdate{
				FolderId: folderID, Project: "docs", UpToSeq: 1,
				Entries: []*peerv1.Entry{{
					Path: "planted.md", Kind: peerv1.EntryKind_ENTRY_KIND_FILE,
					Hash: make([]byte, 32), Size: 1, Seq: 1,
				}},
			}}},
		} {
			err := st.Send(&peerv1.SyncRequest{Message: m})
			if err != nil {
				return err
			}
		}

		for {
			_, err := st.Receive()
			if err != nil {
				return err
			}
		}
	})
}

// A replica is served content only at a path its filter matches, whatever
// it asks for: outside its patterns nothing, and under .git nothing even
// for a project it takes in full. The replica in pkg/replica never asks for
// such a path, so this speaks the stream by hand.
func TestReplicaIsServedOnlyWhatItsFilterMatches(t *testing.T) {
	t.Parallel()

	a := startPeer(t, "a", filesync.Options{})

	files := map[string]string{
		"README.md":   "# docs\n",
		"main.go":     "package main\n",
		".git/config": "[core]\n",
	}

	for p, content := range files {
		a.write("docs/"+p, content)
	}

	a.scan()

	phone := daemontest.PairPhone(t, a.Instance, "phone")

	for _, tc := range []struct {
		full bool
		want map[string]bool
	}{
		{full: false, want: map[string]bool{"README.md": true, "main.go": false, ".git/config": false}},
		{full: true, want: map[string]bool{"README.md": true, "main.go": true, ".git/config": false}},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)

		var (
			got map[string]bool
			err error
		)

		// Until the engine has seen the pairing and finished its first
		// scan it turns a stream away, or closes it to open it again.
		for ctx.Err() == nil {
			got, err = askAsReplica(ctx, phone, tc.full, files)
			if err == nil {
				break
			}

			time.Sleep(20 * time.Millisecond)
		}

		cancel()

		if err != nil {
			t.Fatalf("full=%v: %v", tc.full, err)
		}

		for p, want := range tc.want {
			if got[p] != want {
				t.Errorf("full=%v: %s served: %v, want %v", tc.full, p, got[p], want)
			}
		}
	}
}

// askAsReplica opens a stream as a replica and asks for every file whole,
// returning which were served with their content.
func askAsReplica(
	ctx context.Context, phone *daemontest.Phone, full bool, files map[string]string,
) (map[string]bool, error) {
	served := make(map[string]bool)

	err := phone.Call(ctx, false, func(ctx context.Context, hc *http.Client, base string) error {
		st, err := peerv1connect.NewSyncServiceClient(hc, base).Sync(ctx)
		if err != nil {
			return err
		}

		defer func() { _ = st.CloseResponse() }()

		theirs, err := st.Receive()
		if err != nil {
			return err
		}

		listed := false

		for _, f := range theirs.GetMessage().GetHello().GetFolders() {
			if f.GetFolderId() != folderID {
				continue
			}

			for _, p := range f.GetProjects() {
				listed = listed || p.GetName() == "docs"
			}
		}

		if !listed {
			return errors.New("the project is not listed yet")
		}

		req := &peerv1.GetFiles{RequestId: 7, FolderId: folderID, Project: "docs"}
		paths := make([]string, 0, len(files))

		for p, content := range files {
			sum := blake3.Sum256([]byte(content))
			req.Files = append(req.Files, &peerv1.FileRef{Path: p, Hash: sum[:]})
			paths = append(paths, p)
		}

		for _, m := range []*peerv1.SyncMessage{
			{Message: &peerv1.SyncMessage_Hello{Hello: &peerv1.SyncHello{
				IndexId: "phone-index",
				Folders: []*peerv1.FolderState{{
					FolderId: folderID,
					Projects: []*peerv1.ProjectState{{Name: "docs", Full: full}},
				}},
				Replica: &peerv1.Replica{},
			}}},
			{Message: &peerv1.SyncMessage_GetFiles{GetFiles: req}},
		} {
			err := st.Send(&peerv1.SyncRequest{Message: m})
			if err != nil {
				return err
			}
		}

		data := make(map[string][]byte)

		for {
			m, err := st.Receive()
			if err != nil {
				return err
			}

			batch := m.GetMessage().GetFileBatch()
			if batch == nil || batch.GetRequestId() != 7 {
				continue
			}

			for _, fd := range batch.GetFiles() {
				if fd.GetStatus() == peerv1.FileStatus_FILE_STATUS_OK {
					p := paths[fd.GetIndex()]
					data[p] = append(data[p], fd.GetData()...)
				}
			}

			if batch.GetDone() {
				break
			}
		}

		for p, content := range data {
			served[p] = string(content) == files[p]
		}

		return nil
	})

	return served, err
}

// What a machine ignores is not served to anybody who asks for it, whole by
// its hash or in ranges by its path alone: the ignore rule is what keeps a
// file away from an agent machine (decision BM), and a peer that asks for a
// path it was never offered has gone looking.
func TestAnIgnoredPathIsNotServed(t *testing.T) {
	t.Parallel()

	a := startPeer(t, "a", filesync.Options{})

	files := map[string]string{
		"README.md":       "# docs\n",
		".env":            "TOKEN=hunter2\n",
		"secrets/key.pem": "-----BEGIN KEY-----\n",
	}

	for p, content := range files {
		a.write("docs/"+p, content)
	}

	st := a.Daemon.Rules()

	for _, pattern := range []string{".env", "secrets/"} {
		_, err := st.AddBy(t.Context(), rules.ActorApp, rules.Ignore,
			rules.Scope{Tier: rules.TierGlobal}, pattern)
		if err != nil {
			t.Fatal(err)
		}
	}

	a.scan()

	phone := daemontest.PairPhone(t, a.Instance, "phone")

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	var (
		whole, ranges map[string]bool
		err           error
	)

	for ctx.Err() == nil {
		whole, err = askAsReplica(ctx, phone, true, files)
		if err == nil {
			ranges, err = askRangesAsReplica(ctx, phone, files)
		}

		if err == nil {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	if err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{"README.md": true, ".env": false, "secrets/key.pem": false}

	for p, w := range want {
		if whole[p] != w {
			t.Errorf("%s served whole: %v, want %v", p, whole[p], w)
		}

		if ranges[p] != w {
			t.Errorf("%s served in ranges: %v, want %v", p, ranges[p], w)
		}
	}
}

// askRangesAsReplica opens a stream as a full replica and asks for every
// file as one range, by its path alone, returning which were served with
// their content.
func askRangesAsReplica(
	ctx context.Context, phone *daemontest.Phone, files map[string]string,
) (map[string]bool, error) {
	served := make(map[string]bool)

	err := phone.Call(ctx, false, func(ctx context.Context, hc *http.Client, base string) error {
		st, err := peerv1connect.NewSyncServiceClient(hc, base).Sync(ctx)
		if err != nil {
			return err
		}

		defer func() { _ = st.CloseResponse() }()

		_, err = st.Receive()
		if err != nil {
			return err
		}

		hello := &peerv1.SyncMessage{Message: &peerv1.SyncMessage_Hello{Hello: &peerv1.SyncHello{
			IndexId: "phone-index",
			Folders: []*peerv1.FolderState{{
				FolderId: folderID,
				Projects: []*peerv1.ProjectState{{Name: "docs", Full: true}},
			}},
			Replica: &peerv1.Replica{},
		}}}

		err = st.Send(&peerv1.SyncRequest{Message: hello})
		if err != nil {
			return err
		}

		ids := make(map[uint64]string)
		id := uint64(100)

		for p, content := range files {
			id++
			ids[id] = p

			err := st.Send(&peerv1.SyncRequest{Message: &peerv1.SyncMessage{
				Message: &peerv1.SyncMessage_GetRanges{GetRanges: &peerv1.GetRanges{
					RequestId: id, FolderId: folderID, Project: "docs",
					File:   &peerv1.FileRef{Path: p},
					Ranges: []*peerv1.Range{{Offset: 0, Length: int64(len(content))}},
				}},
			}})
			if err != nil {
				return err
			}
		}

		data := make(map[string][]byte)

		for len(ids) > 0 {
			m, err := st.Receive()
			if err != nil {
				return err
			}

			batch := m.GetMessage().GetFileBatch()
			p, ok := ids[batch.GetRequestId()]

			if batch == nil || !ok {
				continue
			}

			for _, fd := range batch.GetFiles() {
				if fd.GetStatus() == peerv1.FileStatus_FILE_STATUS_OK {
					data[p] = append(data[p], fd.GetData()...)
				}
			}

			if batch.GetDone() {
				delete(ids, batch.GetRequestId())
			}
		}

		for p, content := range data {
			served[p] = string(content) == files[p]
		}

		return nil
	})

	return served, err
}
