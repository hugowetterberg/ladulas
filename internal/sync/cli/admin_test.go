package cli_test

import (
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
)

func TestRemoteAdminCommands(t *testing.T) {
	ws := daemontest.Start(t, "workstation")
	hl := daemontest.Start(t, "headless")

	daemontest.Pair(t, ws, hl)

	remote := hl.ID()[:8]

	// Granting is local only, and needs a terminal.
	r := run(t, ws, typed(t, "y"), "--remote", remote, "peer", "grant-admin", ws.ID()[:8])
	if r.code == 0 || !strings.Contains(r.stderr, "only on the machine itself") {
		t.Fatalf("grant-admin with --remote: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, hl, strings.NewReader("y\n"), "peer", "grant-admin", ws.ID()[:8])
	if r.code == 0 || !strings.Contains(r.stderr, "terminal") {
		t.Fatalf("grant-admin without a terminal: exit %d, %s", r.code, r.stderr)
	}

	// --yes does not get round granting only on the machine itself.
	r = run(t, ws, nil, "--remote", remote, "peer", "grant-admin", "--yes", ws.ID()[:8])
	if r.code == 0 || !strings.Contains(r.stderr, "only on the machine itself") {
		t.Fatalf("grant-admin --yes with --remote: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, ws, nil, "--remote", remote, "peer", "list")
	if r.code == 0 || !strings.Contains(r.stderr, "permission_denied") {
		t.Fatalf("remote peer list before the grant: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, hl, typed(t, "y"), "peer", "grant-admin", ws.ID()[:8])
	if r.code != 0 {
		t.Fatalf("grant-admin: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, hl, nil, "peer", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "paired, admin") {
		t.Fatalf("peer list after the grant: %s%s", r.stdout, r.stderr)
	}

	// The workstation runs commands on the headless peer.
	r = run(t, ws, nil, "--remote", remote, "info")
	if r.code != 0 || !strings.Contains(r.stdout, "headless") {
		t.Fatalf("remote info: exit %d, %s%s", r.code, r.stdout, r.stderr)
	}

	r = run(t, ws, nil, "--remote", remote, "rules", "add", "*.tmp-remote")
	if r.code != 0 {
		t.Fatalf("remote rules add: exit %d, %s%s", r.code, r.stdout, r.stderr)
	}

	r = run(t, ws, nil, "--remote", remote, "conflict", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "No conflicts") {
		t.Fatalf("remote conflict list: exit %d, %s%s", r.code, r.stdout, r.stderr)
	}

	r = run(t, hl, nil, "audit")
	if r.code != 0 || !strings.Contains(r.stdout, "RuleService/AddRule") ||
		!strings.Contains(r.stdout, "workstation") || !strings.Contains(r.stdout, "*.tmp-remote") {
		t.Fatalf("audit on the headless peer: exit %d, %s%s", r.code, r.stdout, r.stderr)
	}

	r = run(t, ws, nil, "audit")
	if r.code != 0 || !strings.Contains(r.stdout, "No remote admin calls") {
		t.Fatalf("audit on the workstation: exit %d, %s%s", r.code, r.stdout, r.stderr)
	}

	r = run(t, ws, nil, "--remote", remote, "peer", "revoke-admin", ws.ID()[:8])
	if r.code == 0 || !strings.Contains(r.stderr, "only on the machine itself") {
		t.Fatalf("revoke-admin with --remote: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, hl, nil, "peer", "revoke-admin", ws.ID()[:8])
	if r.code != 0 {
		t.Fatalf("revoke-admin: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, ws, nil, "--remote", remote, "info")
	if r.code == 0 || !strings.Contains(r.stderr, "permission_denied") {
		t.Fatalf("remote info after revoking: exit %d, %s", r.code, r.stderr)
	}
}

// TestGrantAdminYes: --yes grants admin without a terminal or a question,
// as -y.
func TestGrantAdminYes(t *testing.T) {
	ws := daemontest.Start(t, "workstation")
	hl := daemontest.Start(t, "headless")

	daemontest.Pair(t, ws, hl)

	r := run(t, hl, nil, "peer", "grant-admin", "-y", ws.ID()[:8])
	if r.code != 0 || strings.Contains(r.stderr, "[y/N]") {
		t.Fatalf("grant-admin -y: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, hl, nil, "peer", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "paired, admin") {
		t.Fatalf("peer list after grant-admin -y: %s%s", r.stdout, r.stderr)
	}
}
