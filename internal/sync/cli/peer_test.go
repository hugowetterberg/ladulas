package cli_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/cli"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
)

type result struct {
	code   int
	stdout string
	stderr string
}

func run(t *testing.T, inst *daemontest.Instance, stdin io.Reader, args ...string) result {
	t.Helper()

	var stdout, stderr bytes.Buffer

	root := []string{"ladulas"}
	if len(args) >= 2 && args[0] == "--on" {
		root, args = append(root, args[:2]...), args[2:]
	}

	code := cli.MainWithInput(t.Context(),
		append(append(root, "sync", "--sync-socket", inst.Config.SocketPath), args...),
		stdin, &stdout, &stderr)

	return result{code, stdout.String(), stderr.String()}
}

func TestPeerListShowsNeedsUpgrade(t *testing.T) {
	a := daemontest.Start(t, "a")
	c := daemontest.Start(t, "c", daemontest.WithPeering(peering.Options{
		Protocols: peering.ProtocolRange{Min: peering.ProtocolMax + 1, Max: peering.ProtocolMax + 1},
	}))

	daemontest.Pair(t, a, c)

	r := run(t, a, nil, "peer", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "needs upgrade (this machine") {
		t.Fatalf("a's list doesn't say it needs an upgrade: %s%s", r.stdout, r.stderr)
	}

	r = run(t, c, nil, "peer", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "needs upgrade (peer") {
		t.Fatalf("c's list doesn't say a needs an upgrade: %s%s", r.stdout, r.stderr)
	}
}
