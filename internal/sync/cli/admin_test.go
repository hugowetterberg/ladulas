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

	remote := "headless"

	r := run(t, ws, nil, "--remote", remote, "peer", "list")
	if r.code == 0 || !strings.Contains(r.stderr, "permission_denied") {
		t.Fatalf("remote peer list before the grant: exit %d, %s", r.code, r.stderr)
	}

	// Admin follows the tier, which is Ladulås's to say.
	r = run(t, hl, nil, "peer", "grant-admin", "workstation")
	if r.code == 0 {
		t.Fatal("grant-admin is still a command")
	}

	daemontest.Administers(t, hl, ws, true)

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

	daemontest.Administers(t, hl, ws, false)

	r = run(t, ws, nil, "--remote", remote, "info")
	if r.code == 0 || !strings.Contains(r.stderr, "permission_denied") {
		t.Fatalf("remote info after revoking: exit %d, %s", r.code, r.stderr)
	}
}
