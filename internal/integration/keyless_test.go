package integration_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/testutil"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// M4's acceptance, driven the way it will be used: a build box that holds no
// private key at all, and a desktop that holds one and lends it.
//
// The pairing and the key grant run through the real command line, because
// that is the management surface §14 says it is. What stands in for the tray is
// a handler registered with the engine, which is exactly what the tray is.

// signOnWith drives a real git commit on an instance with a key that lives
// somewhere else, which is the whole of the keyless story from git's side: it
// is configured with a public key and never notices where the private half is.
func signOnWith(
	t *testing.T, inst *peerInstance, publicKey, signer, gitPath, message string,
) (string, string, error) {
	t.Helper()

	repo := t.TempDir()
	env := testutil.Env("LADULAS_SOCK=" + inst.control)

	run := func(args ...string) (string, error) {
		cmd := exec.Command(gitPath, args...)
		cmd.Dir = repo
		cmd.Env = env

		out, err := cmd.CombinedOutput()

		return string(out), err
	}

	must := func(args ...string) string {
		t.Helper()

		out, err := run(args...)
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}

		return out
	}

	must("init", "-q", "-b", "main", ".")
	must("remote", "add", "origin", "git@github.com:example/ladulas.git")
	must("config", "user.name", "Test Author")
	must("config", "user.email", "author@example.test")
	must("config", "gpg.format", "ssh")
	must("config", "gpg.ssh.program", signer)
	must("config", "user.signingkey", "key::"+publicKey)

	write(t, repo, "README.md", "# ladulas-build\n\nThe box that builds it.\n")
	must("add", ".")
	must("commit", "-q", "-m", "the first commit")

	write(t, repo, "socket.go", "package main\n\nfunc main() {}\n")
	must("add", ".")

	if out, err := run("commit", "-q", "-S", "-m", message); err != nil {
		return repo, out, fmt.Errorf("git commit: %w", err)
	}

	allowed := filepath.Join(repo, "allowed_signers")

	err := os.WriteFile(allowed,
		[]byte("author@example.test "+publicKey+"\n"), 0o600)
	if err != nil {
		t.Fatalf("write allowed signers: %v", err)
	}

	must("config", "gpg.ssh.allowedSignersFile", allowed)

	return repo, must("log", "--show-signature", "-1"), nil
}

// waitForBorrowedKey blocks until the requester knows the holder is offering a
// key.
//
// It asks rather than waiting for the heartbeat to bring the news, which is
// what the signing path itself does when it is looking for a key it has not
// been told about: the grant is the holder's to make and there is nothing for
// it to announce over.
func waitForBorrowedKey(t *testing.T, inst *peerInstance, fingerprint string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	deadline := time.Now().Add(30 * time.Second)

	for time.Now().Before(deadline) {
		inst.app.Peer().RefreshKeys(ctx)

		for _, ref := range inst.app.Peer().RemoteKeyRefs() {
			if ref.GetFingerprint() == fingerprint {
				return
			}
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatalf("%s never learned that a peer offers %s", inst.name, fingerprint)
}

// TestKeylessBoxSignsWithTheDesktopsKey is the milestone: a machine with no
// private key commits, because the machine that has one signed for it.
func TestKeylessBoxSignsWithTheDesktopsKey(t *testing.T) {
	git := testutil.RequireTool(t, "git")
	testutil.RequireTool(t, "ssh-keygen")

	cli := buildCLI(t)
	signer := buildSigner(t)

	desktop := startPeerInstance(t, "desktop")
	headless := startKeylessInstance(t, "headless")

	human := &handHandler{
		name: "desktop",
		answer: &approval.Answer{
			Decision: ladulasv1.Decision_DECISION_APPROVE,
			Reason:   "approved at the desktop",
		},
	}
	defer desktop.app.RegisterApprover(human)()

	pairOverTheCommandLine(t, cli, desktop, headless)

	keys := desktop.app.Vault().KeyRefs()
	if len(keys) != 1 {
		t.Fatalf("the desktop holds %d keys", len(keys))
	}

	// Pairing granted directions, never keys. Lending one is a third decision
	// and a separate command (§7).
	if refs := headless.app.Peer().RemoteKeyRefs(); len(refs) != 0 {
		t.Fatalf("a freshly paired box already borrows %d keys", len(refs))
	}

	granted := runCLI(t, cli, desktop,
		"peers", "allow", "headless", "--request", "--key", "work")

	t.Logf("desktop: ladulas peers allow headless --request --key work\n%s", granted)

	if !strings.Contains(granted, "may sign with") {
		t.Errorf("the grant said %q", granted)
	}

	waitForBorrowedKey(t, headless, keys[0].GetFingerprint())

	// The headless box's own listing says where the key it can use lives.
	listing := runCLI(t, cli, headless, "keys", "list")

	t.Logf("headless: ladulas keys list\n%s", listing)

	if !strings.Contains(listing, "no keys of its own") {
		t.Errorf("the keyless box claims keys of its own:\n%s", listing)
	}

	if !strings.Contains(listing, "desktop") {
		t.Errorf("the keyless box does not say where its key lives:\n%s", listing)
	}

	_, verified, err := signOnWith(t, headless, desktop.publicKey, signer, git,
		"tighten the socket permissions\n\nThe agent socket was 0644.")
	if err != nil {
		t.Fatalf("the commit was not signed: %v\n%s", err, verified)
	}

	if !strings.Contains(verified, `Good "git" signature`) {
		t.Fatalf("git did not verify the signature:\n%s", verified)
	}

	// The desktop was shown the commit from a named machine, and checked for
	// itself that the commit shown is the one being signed (§5).
	shown := human.last()
	if shown == nil {
		t.Fatal("the desktop was never asked")
	}

	if shown.Msg.GetRequester().GetInstanceId() != headless.fingerprint() {
		t.Errorf("the desktop was shown %q as the requester",
			shown.Msg.GetRequester().GetInstanceId())
	}

	git2 := shown.Msg.GetSshsig().GetGitContext()

	if !git2.GetVerifiedAgainstPayload() {
		t.Errorf("the holder did not verify the commit: %s",
			git2.GetVerificationError())
	}

	if git2.GetParsed().GetSubject() != "tighten the socket permissions" {
		t.Errorf("the desktop was shown %q", git2.GetParsed().GetSubject())
	}

	// Both logs hold the decision, and the requester's holds the holder's own
	// signature over it rather than only its account of what happened.
	requireApprovedDecision(t, desktop.audit, false, desktop.fingerprint())
	requireApprovedDecision(t, headless.audit, true, desktop.fingerprint())
}
