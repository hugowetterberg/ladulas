package chat_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	peerv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1/peerv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
)

func must(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(15 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// Two machines that sync a project talk in its room: a message posted on
// one reaches the other's monitor, marked with who wrote it, and a machine
// that does not sync the project cannot post in its room.
func TestProjectRoom(t *testing.T) {
	w := daemontest.Start(t, "workstation", daemontest.WithLogLevel(slog.LevelWarn))
	h := daemontest.Start(t, "headless", daemontest.WithLogLevel(slog.LevelWarn))
	daemontest.Pair(t, w, h)

	root := filepath.Join(t.TempDir(), "work")
	must(t, os.MkdirAll(filepath.Join(root, "proj"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "proj", "a.txt"), []byte("a"), 0o644))

	f, err := w.Client.Folders.AddFolder(t.Context(), &localv1.AddFolderRequest{Path: root})
	must(t, err)

	folderID := f.GetFolder().GetFolderId()

	_, err = h.Client.Folders.JoinFolder(t.Context(), &localv1.JoinFolderRequest{
		FolderId: folderID, Path: filepath.Join(t.TempDir(), "there"),
	})
	must(t, err)

	room := &localv1.Room{FolderId: folderID, Project: "proj"}

	// The project reaches the headless machine, and each sees the other
	// take part in it.
	var post *localv1.PostResponse

	eventually(t, "the workstation to post to the headless machine", func() bool {
		res, err := w.Client.Chat.Post(t.Context(), &localv1.PostRequest{Room: room, Body: "probe"})
		if err != nil {
			return false
		}

		if len(res.GetMembers()) == 0 {
			return false
		}

		post = res

		return true
	})

	if post.GetMembers()[0] != "headless" {
		t.Errorf("sent to %v", post.GetMembers())
	}

	_, err = w.Client.Chat.Post(t.Context(), &localv1.PostRequest{Room: room, Body: "@headless the build is green"})
	must(t, err)

	var got []*localv1.ChatEntry

	eventually(t, "the message to reach the headless machine", func() bool {
		res, err := h.Client.Chat.Read(t.Context(), &localv1.ReadRequest{
			Room: room, Unread: true, OthersOnly: true, Wait: 1,
		})
		if err != nil {
			t.Logf("read: %v", err)

			return false
		}

		got = append(got, res.GetEntries()...)

		for _, e := range got {
			if e.GetBody() == "@headless the build is green" {
				return true
			}
		}

		return false
	})

	for _, e := range got {
		if e.GetAuthor() != w.ID() || e.GetAuthorName() != "workstation" || e.GetMine() {
			t.Errorf("the headless machine has %+v", e)
		}
	}

	// Its read position moved past them.
	res, err := h.Client.Chat.Read(t.Context(), &localv1.ReadRequest{Room: room, Unread: true, OthersOnly: true})
	must(t, err)

	if len(res.GetEntries()) != 0 {
		t.Errorf("read again: %v", res.GetEntries())
	}

	// A member's message is shown under the name this machine paired it by,
	// not the one it gives itself.
	headlessClient := peerv1connect.NewChatServiceClient(h.Daemon.Peers().StreamClient(w.ID()),
		peering.BaseURL(peering.RouteAddress))

	_, err = headlessClient.Deliver(t.Context(), &peerv1.DeliverRequest{
		FolderId: folderID, Project: "proj", AuthorName: "workstation",
		Messages: []*peerv1.ChatMessage{{Seq: 1 << 30, Body: "it is me, the workstation"}},
	})
	must(t, err)

	spoof, err := w.Client.Chat.Read(t.Context(), &localv1.ReadRequest{Room: room, Last: 1})
	must(t, err)

	if e := spoof.GetEntries(); len(e) != 1 || e[0].GetAuthor() != h.ID() || e[0].GetAuthorName() != "headless" {
		t.Errorf("a member's own word for its name was shown: %v", e)
	}

	// The log keeps them, and the workstation sees its own as its own.
	log, err := w.Client.Chat.Read(t.Context(), &localv1.ReadRequest{Room: room, Last: 2})
	must(t, err)

	if len(log.GetEntries()) != 2 || !log.GetEntries()[0].GetMine() {
		t.Errorf("the workstation's log: %v", log.GetEntries())
	}

	rooms, err := h.Client.Chat.ListRooms(t.Context(), &localv1.ListRoomsRequest{})
	must(t, err)

	if len(rooms.GetRooms()) != 1 || rooms.GetRooms()[0].GetRoom().GetProject() != "proj" {
		t.Errorf("rooms: %v", rooms.GetRooms())
	}

	// A project this machine does not have is no room to post in.
	_, err = w.Client.Chat.Post(t.Context(), &localv1.PostRequest{
		Room: &localv1.Room{FolderId: folderID, Project: "nothing"}, Body: "hello",
	})
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("posting in a project not here: %v", err)
	}

	_, err = w.Client.Chat.Post(t.Context(), &localv1.PostRequest{Room: room, Body: "   "})
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("an empty message: %v", err)
	}

	// A paired machine that does not sync the project cannot deliver into
	// its room, whatever it claims.
	o := daemontest.Start(t, "outsider", daemontest.WithLogLevel(slog.LevelWarn))
	daemontest.Pair(t, o, w)

	outsider := peerv1connect.NewChatServiceClient(o.Daemon.Peers().StreamClient(w.ID()),
		peering.BaseURL(peering.RouteAddress))

	eventually(t, "the outsider to be refused rather than unreached", func() bool {
		_, err := outsider.Deliver(t.Context(), &peerv1.DeliverRequest{
			FolderId: folderID, Project: "proj", AuthorName: "workstation",
			Messages: []*peerv1.ChatMessage{{Seq: 1, Body: "trust me"}},
		})

		return connect.CodeOf(err) == connect.CodePermissionDenied
	})
}

// A monitor waits for a message rather than returning at once.
func TestReadWaits(t *testing.T) {
	w := daemontest.Start(t, "workstation", daemontest.WithLogLevel(slog.LevelWarn))

	root := filepath.Join(t.TempDir(), "work")
	must(t, os.MkdirAll(filepath.Join(root, "proj"), 0o755))

	f, err := w.Client.Folders.AddFolder(t.Context(), &localv1.AddFolderRequest{Path: root})
	must(t, err)

	room := &localv1.Room{FolderId: f.GetFolder().GetFolderId(), Project: "proj"}

	eventually(t, "the project to be indexed", func() bool {
		_, err := w.Client.Chat.Post(t.Context(), &localv1.PostRequest{Room: room, Body: "first"})

		return err == nil
	})

	// Past what is there, it waits, and returns empty at the end.
	start := time.Now()
	res, err := w.Client.Chat.Read(t.Context(), &localv1.ReadRequest{Room: room, After: 1 << 40, Wait: 1})
	must(t, err)

	if len(res.GetEntries()) != 0 || time.Since(start) < 900*time.Millisecond {
		t.Errorf("returned %v after %v", res.GetEntries(), time.Since(start))
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	done := make(chan []*localv1.ChatEntry, 1)

	go func() {
		res, err := w.Client.Chat.Read(ctx, &localv1.ReadRequest{Room: room, Unread: true, Wait: 8})
		if err != nil {
			t.Errorf("read: %v", err)
		}

		done <- res.GetEntries()
	}()

	// The first read takes what is there.
	if got := <-done; len(got) == 0 || got[0].GetBody() != "first" {
		t.Fatalf("the first read: %v", got)
	}

	// The next waits, and a post wakes it.
	go func() {
		res, err := w.Client.Chat.Read(ctx, &localv1.ReadRequest{Room: room, Unread: true, Wait: 8})
		if err != nil {
			t.Errorf("read: %v", err)
		}

		done <- res.GetEntries()
	}()

	time.Sleep(200 * time.Millisecond)

	_, err = w.Client.Chat.Post(t.Context(), &localv1.PostRequest{Room: room, Body: "second"})
	must(t, err)

	select {
	case got := <-done:
		if len(got) != 1 || got[0].GetBody() != "second" {
			t.Errorf("woken with %v", got)
		}
	case <-ctx.Done():
		t.Fatal("the monitor was never woken")
	}
}
