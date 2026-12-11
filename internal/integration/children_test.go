package integration_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A real ladulasd starts its children (decision BO): the sync process, by
// running itself again. These tests start one the way the unit does and
// look at its children from the outside, through `ladulas child`.

// activeUnitsEnv names the file the stand-in systemctl reads: the units it
// says are active, one per line.
const activeUnitsEnv = "LADULAS_TEST_ACTIVE_UNITS"

// isolateChildren keeps every ladulasd these tests start, and the children
// it starts, away from the developer's own: the sync process's state and
// configuration go under a scratch directory, the state directory named
// outright so that a daemon off the default data directory still starts a
// sync process, and systemctl is a stand-in that says no unit is active
// unless a test says otherwise — the machine running the tests may well run
// the old ladulas-sync.service.
func isolateChildren() (func(), error) {
	dir, err := os.MkdirTemp("", "ladulas-children")
	if err != nil {
		return nil, fmt.Errorf("make a scratch directory: %w", err)
	}

	bin := filepath.Join(dir, "bin")

	if err := os.MkdirAll(bin, 0o700); err != nil {
		return nil, fmt.Errorf("make the stand-ins' directory: %w", err)
	}

	script := `#!/bin/sh
for a; do unit="$a"; done
if [ -n "$` + activeUnitsEnv + `" ] && grep -qx "$unit" "$` + activeUnitsEnv + `" 2>/dev/null; then
	exit 0
fi
exit 3
`

	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o700); err != nil { //nolint:gosec // a script the test runs
		return nil, fmt.Errorf("write the systemctl stand-in: %w", err)
	}

	for name, value := range map[string]string{
		"XDG_STATE_HOME":  filepath.Join(dir, "state"),
		"XDG_CONFIG_HOME": filepath.Join(dir, "config"),
		// The test daemons' data directories are not the default, and such
		// a ladulasd starts a sync process only when it is given a state
		// directory of its own.
		"LADULAS_SYNC_STATE_DIR": filepath.Join(dir, "sync-state"),
		"PATH":                   bin + string(os.PathListSeparator) + os.Getenv("PATH"),
	} {
		if err := os.Setenv(name, value); err != nil {
			return nil, fmt.Errorf("set %s: %w", name, err)
		}
	}

	return func() {
		_ = os.RemoveAll(dir)
	}, nil
}

// childLine is the row `ladulas child` prints for name.
func childLine(out, name string) []string {
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == name {
			return fields
		}
	}

	return nil
}

// waitForChild waits until `ladulas child` shows name in state, and
// returns what it printed.
func (b *daemonBox) waitForChild(t *testing.T, cli, name, state string) string {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for {
		out, _ := b.quietCLI(cli, "child")
		if fields := childLine(out, name); fields != nil && fields[1] == state {
			return out
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s never became %s:\n%s\nladulasd said:\n%s", name, state, out, b.log(t))
		}

		time.Sleep(100 * time.Millisecond)
	}
}

// quietCLI runs the command line without logging it, for polling.
func (b *daemonBox) quietCLI(binary string, args ...string) (string, error) {
	cmd := exec.Command(binary, args...) //nolint:noctx // a test polling the command line
	cmd.Env = b.env

	out, err := cmd.CombinedOutput()

	return string(out), err
}

func childPID(t *testing.T, out, name string) int {
	t.Helper()

	fields := childLine(out, name)
	if fields == nil {
		t.Fatalf("no %s in:\n%s", name, out)
	}

	pid, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatalf("%s has no pid in:\n%s", name, out)
	}

	return pid
}

func restarts(t *testing.T, out, name string) int {
	t.Helper()

	fields := childLine(out, name)

	n, err := strconv.Atoi(fields[len(fields)-1])
	if err != nil {
		t.Fatalf("no restart count for %s in:\n%s", name, out)
	}

	return n
}

// TestADaemonKeepsItsSyncChild: the sync process is a child of a real
// ladulasd. Unmigrated it is blocked, says what to run and is not started
// again until asked; migrated and started, it runs; killed, it is started
// again; stopped with SIGSTOP, it misses its heartbeat and is killed and
// started again; and while its old unit is active, it is refused.
func TestADaemonKeepsItsSyncChild(t *testing.T) {
	cli := buildCLI(t)

	units := filepath.Join(t.TempDir(), "active-units")
	if err := os.WriteFile(units, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	box := startDaemonBoxWith(t, "none",
		activeUnitsEnv+"="+units,
		"LADULAS_CHILD_HEARTBEAT=100ms",
		"LADULAS_CHILD_HEARTBEAT_TIMEOUT=1s",
		"LADULAS_CHILD_BACKOFF=100ms")

	waitForSocket(t, box.control)

	// Sealed, sync waits for the unlock.
	box.waitForChild(t, cli, "sync", "waiting")

	box.mustCLI(t, cli, testPassphrase+"\n", "unlock", "--stdin")

	// The database has never been migrated, which the daemon never does by
	// itself: blocked, with what to run.
	out := box.waitForChild(t, cli, "sync", "blocked")
	if !strings.Contains(out, "ladulasd sync migrate") {
		t.Errorf("the blocked child does not say what to run:\n%s", out)
	}

	status := box.mustCLI(t, cli, "", "status")
	if !strings.Contains(status, "blocked") {
		t.Errorf("status does not show the blocked child:\n%s", status)
	}

	doctor, _ := box.cli(t, cli, "", "doctor")
	if !strings.Contains(doctor, "Child sync") || !strings.Contains(doctor, "ladulas child start sync") {
		t.Errorf("doctor does not report the blocked child:\n%s", doctor)
	}

	// Blocked stays blocked: nothing starts it again by itself.
	time.Sleep(time.Second)

	if fields := childLine(box.mustCLI(t, cli, "", "child"), "sync"); fields[1] != "blocked" {
		t.Fatalf("a blocked child became %s by itself", fields[1])
	}

	box.mustCLI(t, box.daemonBinary, "", "sync", "migrate", "--no-import")
	box.mustCLI(t, cli, "", "child", "start", "sync")

	out = box.waitForChild(t, cli, "sync", "running")
	first := childPID(t, out, "sync")

	// Its log reaches the daemon's, under its name.
	if !regexp.MustCompile(`child=sync`).MatchString(box.log(t)) {
		t.Errorf("the child's log is not in the daemon's:\n%s", box.log(t))
	}

	// Killed, it is started again.
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	out = box.waitForNewChild(t, cli, "sync", first)
	second := childPID(t, out, "sync")

	if restarts(t, out, "sync") < 2 {
		t.Errorf("the restart count did not move:\n%s", out)
	}

	// Hung, it misses its heartbeat, and is killed and started again.
	if err := syscall.Kill(second, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}

	box.waitForNewChild(t, cli, "sync", second)

	if !strings.Contains(box.mustCLI(t, cli, "", "child"), "heartbeat") {
		t.Errorf("`ladulas child` does not say the heartbeat was missed")
	}

	// While the old unit is active, the child is refused, and says what to
	// run.
	if err := os.WriteFile(units, []byte("ladulas-sync.service\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	box.mustCLI(t, cli, "", "child", "start", "sync")

	out = box.waitForChild(t, cli, "sync", "blocked")
	if !strings.Contains(out, "systemctl --user disable --now ladulas-sync.service") {
		t.Errorf("the refusal does not say what to run:\n%s", out)
	}

	if err := os.WriteFile(units, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	box.mustCLI(t, cli, "", "child", "start", "sync")
	box.waitForChild(t, cli, "sync", "running")
}

// waitForNewChild waits for name to be running as a process other than
// old.
func (b *daemonBox) waitForNewChild(t *testing.T, cli, name string, old int) string {
	t.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for {
		out, _ := b.quietCLI(cli, "child")
		if fields := childLine(out, name); fields != nil && fields[1] == "running" && fields[2] != strconv.Itoa(old) {
			return out
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s was never started again:\n%s\nladulasd said:\n%s", name, out, b.log(t))
		}

		time.Sleep(100 * time.Millisecond)
	}
}

// startBrokerChild runs inst's broker as its child, in this process, and
// returns the socket it serves its clients on.
func startBrokerChild(t *testing.T, inst *peerInstance) string {
	t.Helper()

	socket := filepath.Join(shortDir(t), "broker.sock")
	inst.app.Config.BrokerSocket = socket

	attachChildren(t, inst, map[string]child.RunFunc{
		child.Broker: func(ctx context.Context, link *child.Link, log *slog.Logger) error {
			return broker.RunChild(ctx, link, log, broker.ChildOptions{
				ConfigDir:  inst.app.Config.ConfigDir,
				Socket:     socket,
				SyncSocket: filepath.Join(filepath.Dir(inst.control), "sync.sock"),
				Name:       inst.name,
			})
		},
	})

	waitForSocket(t, socket)

	return socket
}

// TestADaemonRunsItsBrokerChild: the broker is a child of a real ladulasd,
// on every machine, and `ladulas exec` reaches it on its socket; the run is
// decided by ladulasd, which the broker asks over its channel, and a card
// on a front end answers it. Killed, the broker comes back and runs the
// next one; while its old unit is active, it is refused.
func TestADaemonRunsItsBrokerChild(t *testing.T) {
	cli := buildCLI(t)

	units := filepath.Join(t.TempDir(), "active-units")
	if err := os.WriteFile(units, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	box := startDaemonBoxWith(t, "none",
		activeUnitsEnv+"="+units,
		"LADULAS_CHILD_BACKOFF=100ms")

	waitForSocket(t, box.control)
	box.mustCLI(t, cli, testPassphrase+"\n", "unlock", "--stdin")

	if err := broker.WriteCommandFile(
		filepath.Join(box.configDir, "broker", broker.CommandsFile),
		broker.CommandFile{Commands: map[string]broker.Command{"echo": {CwdDefault: "/"}}},
	); err != nil {
		t.Fatal(err)
	}

	host := newScreen(&approval.Answer{Decision: ladulasv1.Decision_DECISION_APPROVE})
	attach(t, box.control, host)

	out := box.waitForChild(t, cli, "broker", "running")
	first := childPID(t, out, "broker")

	if got := box.mustCLI(t, cli, "", "exec", "echo", "hello"); !strings.Contains(got, "hello") {
		t.Fatalf("exec through the broker said:\n%s", got)
	}

	cards := host.cards()
	if len(cards) != 1 || cards[0].Request.Msg.GetToolUse().GetCommand() != "echo" {
		t.Fatalf("the run was decided by %d cards", len(cards))
	}

	// The card names the broker as the process that asked: the channel
	// carries the child's identity the way the socket's credentials did.
	if pid := cards[0].Request.Msg.GetRequester().GetProcess().GetPid(); int(pid) != first {
		t.Errorf("the card names process %d, want the broker's %d", pid, first)
	}

	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	box.waitForNewChild(t, cli, "broker", first)

	if got := box.mustCLI(t, cli, "", "exec", "echo", "again"); !strings.Contains(got, "again") {
		t.Fatalf("exec through the restarted broker said:\n%s", got)
	}

	if err := os.WriteFile(units, []byte("ladulas-broker.service\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	box.mustCLI(t, cli, "", "child", "restart", "broker")

	out = box.waitForChild(t, cli, "broker", "blocked")
	if !strings.Contains(out, "systemctl --user disable --now ladulas-broker.service") {
		t.Errorf("the refusal does not say what to run:\n%s", out)
	}

	if got, err := box.cli(t, cli, "", "exec", "echo", "refused"); err == nil {
		t.Errorf("exec with the broker blocked succeeded:\n%s", got)
	}
}
