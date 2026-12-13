package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
)

func waitOutput(t *testing.T, what string, run func() string, want string) {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for {
		out := run()
		if strings.Contains(out, want) {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; last output:\n%s", what, out)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()

	err := os.MkdirAll(filepath.Dir(p), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(p, []byte(content), 0o644)
	if err != nil {
		t.Fatal(err)
	}
}

// A trusted machine shares a folder from its side: an agent machine joins
// at once and seeds from it; a trusted machine is invited, and accepts or
// declines.
func TestFolderShare(t *testing.T) {
	lazlo := daemontest.Start(t, "lazlo")
	horatio := daemontest.Start(t, "horatio")
	guppy := daemontest.Start(t, "guppy")
	marten := daemontest.Start(t, "marten")

	daemontest.PairAgent(t, lazlo, horatio)
	daemontest.Pair(t, lazlo, guppy)
	daemontest.Pair(t, lazlo, marten)

	root := filepath.Join(t.TempDir(), "Projects")
	writeFile(t, filepath.Join(root, "proj", "f.txt"), "lazlo's\n")

	out, code := runCLI(t, lazlo, "folder", "add", root)
	if code != 0 {
		t.Fatalf("folder add exited %d: %s", code, out)
	}

	_, hint, _ := strings.Cut(out, "ladulas sync folder join")
	id := strings.Fields(hint)[0]

	// horatio has a stale copy already: its version loses.
	agentRoot := filepath.Join(t.TempDir(), "Projects")
	writeFile(t, filepath.Join(agentRoot, "proj", "f.txt"), "horatio's stale copy\n")

	out, code = runCLI(t, lazlo, "folder", "share", root, "horatio", "--path", agentRoot, "--ours-wins")
	if code != 0 || !strings.Contains(out, "horatio joined") {
		t.Fatalf("share with the agent machine exited %d: %s", code, out)
	}

	waitOutput(t, "horatio to have caught up", func() string {
		b, _ := os.ReadFile(filepath.Join(agentRoot, "proj", "f.txt"))

		out, _ := runCLI(t, horatio, "folder", "sharing", id)

		return string(b) + out
	}, "lazlo's\n")

	waitOutput(t, "horatio's seed to end", func() string {
		out, _ := runCLI(t, horatio, "folder", "sharing", id)
		if strings.Contains(out, "Seeding") {
			return out
		}

		return "ended"
	}, "ended")

	waitOutput(t, "lazlo to list horatio as sharing", func() string {
		out, _ := runCLI(t, lazlo, "folder", "sharing", id)

		return out
	}, "horatio")

	if out, _ := runCLI(t, lazlo, "folder", "sharing", id); !lineHas(out, "horatio", "shared") {
		t.Errorf("lazlo's sharing does not show horatio as shared:\n%s", out)
	}

	// An agent machine shares nothing.
	if out, code := runCLI(t, horatio, "folder", "share", id, "lazlo"); code == 0 {
		t.Errorf("an agent machine shared a folder: %s", out)
	}

	// A trusted machine is invited, and chooses where the folder goes.
	out, code = runCLI(t, lazlo, "folder", "share", root, "guppy", "--ours-wins")
	if code != 0 || !strings.Contains(out, "Invited guppy") {
		t.Fatalf("share with a trusted machine exited %d: %s", code, out)
	}

	if out, _ := runCLI(t, lazlo, "folder", "sharing", id); !lineHas(out, "guppy", "invited") {
		t.Errorf("lazlo's sharing does not show guppy as invited:\n%s", out)
	}

	out, _ = runCLI(t, guppy, "folder", "invites")
	if !strings.Contains(out, id) || !strings.Contains(out, "lazlo") || !strings.Contains(out, "their copy wins") {
		t.Fatalf("guppy's invitations:\n%s", out)
	}

	guppyRoot := filepath.Join(t.TempDir(), "elsewhere")

	out, code = runCLI(t, guppy, "folder", "accept", id, guppyRoot)
	if code != 0 || !strings.Contains(out, "seeds from lazlo") {
		t.Fatalf("accept exited %d: %s", code, out)
	}

	waitOutput(t, "the folder to reach guppy", func() string {
		b, _ := os.ReadFile(filepath.Join(guppyRoot, "proj", "f.txt"))

		return string(b)
	}, "lazlo's\n")

	waitOutput(t, "lazlo to list guppy as sharing", func() string {
		out, _ := runCLI(t, lazlo, "folder", "sharing", id)
		if lineHas(out, "guppy", "shared") {
			return "shared"
		}

		return out
	}, "shared")

	if out, _ := runCLI(t, guppy, "folder", "invites"); !strings.Contains(out, "No invitations") {
		t.Errorf("guppy still lists an accepted invitation:\n%s", out)
	}

	// A declined invitation tells the machine that sent it.
	out, code = runCLI(t, lazlo, "folder", "share", root, "marten")
	if code != 0 {
		t.Fatalf("share with marten exited %d: %s", code, out)
	}

	out, code = runCLI(t, marten, "folder", "decline", id)
	if code != 0 {
		t.Fatalf("decline exited %d: %s", code, out)
	}

	if out, _ := runCLI(t, lazlo, "folder", "sharing", id); !lineHas(out, "marten", "not shared") {
		t.Errorf("lazlo still shows marten as invited after it declined:\n%s", out)
	}

	// Sharing again with a machine that has the folder is refused.
	if out, code := runCLI(t, lazlo, "folder", "share", root, "guppy"); code == 0 {
		t.Errorf("sharing with a machine that has the folder succeeded: %s", out)
	}
}

// lineHas reports whether a line of out holds all of the words.
func lineHas(out string, words ...string) bool {
	for line := range strings.SplitSeq(out, "\n") {
		all := true

		for _, w := range words {
			all = all && strings.Contains(line, w)
		}

		if all {
			return true
		}
	}

	return false
}
