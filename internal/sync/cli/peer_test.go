package cli_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/cli"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"golang.org/x/sys/unix"
)

// openPTY opens a pseudo-terminal, so that a test can confirm a prompt the
// way a person at a terminal would.
func openPTY(t *testing.T) (controller, terminal *os.File) {
	t.Helper()

	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		t.Skipf("no pseudo-terminals: %v", err)
	}

	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = m.Close() })

	err = unix.IoctlSetPointerInt(int(m.Fd()), unix.TIOCSPTLCK, 0)
	if err != nil {
		t.Fatalf("unlock pty: %v", err)
	}

	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("pty number: %v", err)
	}

	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = s.Close() })

	return m, s
}

// typed returns a terminal on which answer has been typed.
func typed(t *testing.T, answer string) *os.File {
	t.Helper()

	m, s := openPTY(t)

	_, err := io.WriteString(m, answer+"\n")
	if err != nil {
		t.Fatal(err)
	}

	return s
}

type result struct {
	code   int
	stdout string
	stderr string
}

func run(t *testing.T, inst *daemontest.Instance, stdin io.Reader, args ...string) result {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code := cli.MainWithInput(t.Context(),
		append([]string{"psync", "--socket", inst.Config.SocketPath}, args...),
		stdin, &stdout, &stderr)

	return result{code, stdout.String(), stderr.String()}
}

func peerState(t *testing.T, inst *daemontest.Instance, id string) localv1.PeerState {
	t.Helper()

	res, err := inst.Client.Peers.ListPeers(t.Context(), &localv1.ListPeersRequest{})
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range res.GetPeers() {
		if p.GetId() == id {
			return p.GetState()
		}
	}

	return localv1.PeerState_PEER_STATE_UNSPECIFIED
}

func TestPeerCommandsRefuseWithoutTerminal(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")

	// What an agent's shell gives a command: a pipe or a file, never a
	// terminal, whatever is written to it.
	r := run(t, a, strings.NewReader("y\n"), "peer", "add", b.PeerAddr())
	if r.code == 0 || !strings.Contains(r.stderr, "terminal") {
		t.Fatalf("peer add without a terminal: exit %d, %q", r.code, r.stderr)
	}

	if peerState(t, a, b.ID()) != localv1.PeerState_PEER_STATE_UNSPECIFIED {
		t.Fatal("peer add approved a peer without a terminal")
	}

	r = run(t, a, typed(t, "y"), "peer", "add", b.PeerAddr())
	if r.code != 0 {
		t.Fatalf("peer add: exit %d: %s", r.code, r.stderr)
	}

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = devNull.Close() }()

	for _, stdin := range []io.Reader{strings.NewReader("y\n"), devNull} {
		r = run(t, b, stdin, "peer", "accept", a.ID())
		if r.code == 0 || !strings.Contains(r.stderr, "terminal") {
			t.Fatalf("peer accept without a terminal: exit %d, %q", r.code, r.stderr)
		}
	}

	if got := peerState(t, b, a.ID()); got != localv1.PeerState_PEER_STATE_PENDING {
		t.Fatalf("a is %v on b after a refused accept, want pending", got)
	}
}

func TestPeerCommands(t *testing.T) {
	a := daemontest.Start(t, "a")
	b := daemontest.Start(t, "b")

	// Declining at the prompt approves nothing.
	r := run(t, a, typed(t, "n"), "peer", "add", b.PeerAddr())
	if r.code == 0 || peerState(t, a, b.ID()) != localv1.PeerState_PEER_STATE_UNSPECIFIED {
		t.Fatalf("declined add: exit %d, %s", r.code, r.stderr)
	}

	// The expected fingerprint, if given, must match.
	r = run(t, a, typed(t, "y"), "peer", "add", "--id", a.ID(), b.PeerAddr())
	if r.code == 0 || !strings.Contains(r.stderr, "presents") {
		t.Fatalf("add with the wrong --id: exit %d, %s", r.code, r.stderr)
	}

	r = run(t, a, typed(t, "y"), "peer", "add", "--id", b.ID(), b.PeerAddr())
	if r.code != 0 {
		t.Fatalf("peer add: exit %d: %s", r.code, r.stderr)
	}

	if !strings.Contains(r.stderr, b.ID()[:4]) || !strings.Contains(r.stdout, "psync peer accept") {
		t.Errorf("peer add output: %s\n%s", r.stderr, r.stdout)
	}

	// The list's short ID is accepted back.
	r = run(t, b, nil, "peer", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "pending") {
		t.Fatalf("peer list on b: exit %d: %s%s", r.code, r.stdout, r.stderr)
	}

	r = run(t, b, typed(t, "yes"), "peer", "accept", strings.ToLower(a.ID()[:8]))
	if r.code != 0 || !strings.Contains(r.stdout, "Paired") {
		t.Fatalf("peer accept: exit %d: %s%s", r.code, r.stdout, r.stderr)
	}

	for _, side := range [][2]*daemontest.Instance{{a, b}, {b, a}} {
		if got := peerState(t, side[0], side[1].ID()); got != localv1.PeerState_PEER_STATE_PAIRED {
			t.Errorf("%s sees %s as %v", side[0].Name, side[1].Name, got)
		}
	}

	r = run(t, a, nil, "peer", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "paired") || !strings.Contains(r.stdout, `b`) {
		t.Fatalf("peer list on a: exit %d: %s%s", r.code, r.stdout, r.stderr)
	}

	r = run(t, a, nil, "peer", "forget", b.ID()[:6])
	if r.code != 0 || peerState(t, a, b.ID()) != localv1.PeerState_PEER_STATE_UNSPECIFIED {
		t.Fatalf("peer forget: exit %d: %s", r.code, r.stderr)
	}

	r = run(t, a, nil, "peer", "forget", b.ID()[:6])
	if r.code == 0 {
		t.Fatal("forgetting an unknown peer succeeded")
	}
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
