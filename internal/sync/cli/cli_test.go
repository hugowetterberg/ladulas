package cli_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/cli"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/systemd"
)

// syncBuffer is a bytes.Buffer safe for the daemon goroutine to write while
// the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func TestDaemonAndInfo(t *testing.T) {
	cfg := daemontest.NewConfig(t)
	global := []string{
		"psync",
		"--state-dir", cfg.StateDir,
		"--config-dir", cfg.ConfigDir,
		"--socket", cfg.SocketPath,
		"--psync-state-dir", cfg.PsyncStateDir,
	}

	// The daemon does not migrate its own schema; the operator does, first.
	if code := cli.Main(t.Context(), append(append([]string{}, global...), "migrate"),
		io.Discard, io.Discard); code != 0 {
		t.Fatalf("migrate: exit %d", code)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var logs syncBuffer

	exit := make(chan int, 1)

	route, peerSocket := fakeRoute(t)

	go func() {
		args := append(append([]string{}, global...),
			"daemon", "--log-format", "json", "--log-level", "debug",
			"--route-socket", route, "--peer-socket", peerSocket, "--mcp-addr", "127.0.0.1:0")
		exit <- cli.Main(ctx, args, &logs, &logs)
	}()

	var out bytes.Buffer

	deadline := time.Now().Add(10 * time.Second)

	for {
		out.Reset()

		code := cli.Main(t.Context(), append(append([]string{}, global...), "info"),
			&out, &out)
		if code == 0 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("daemon never answered: %s\nlogs:\n%s", out.String(), logs.String())
		}

		time.Sleep(20 * time.Millisecond)
	}

	if !strings.Contains(out.String(), "state dir:      "+cfg.StateDir) {
		t.Errorf("unexpected info output:\n%s", out.String())
	}

	cancel()

	if code := <-exit; code != 0 {
		t.Fatalf("daemon exit status %d, logs:\n%s", code, logs.String())
	}

	if !strings.Contains(logs.String(), `"msg":"daemon ready"`) {
		t.Errorf("no readiness log line:\n%s", logs.String())
	}
}

func TestNewerSchemaExitStatus(t *testing.T) {
	current, err := db.LoadMigrations(db.Migrations())
	if err != nil {
		t.Fatal(err)
	}

	newer := fstest.MapFS{
		"29990101000000_new.sql": {Data: []byte(`CREATE TABLE b(x INTEGER) STRICT;`)},
	}

	for _, m := range current {
		newer[m.ID+".sql"] = &fstest.MapFile{Data: []byte(m.SQL)}
	}

	inst := daemontest.Start(t, "newer", daemontest.WithMigrations(newer))

	err = inst.Stop()
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer

	route, peerSocket := fakeRoute(t)

	code := cli.Main(t.Context(), []string{
		"psync",
		"--state-dir", inst.Config.StateDir,
		"--config-dir", inst.Config.ConfigDir,
		"--socket", inst.Config.SocketPath,
		"--psync-state-dir", inst.Config.PsyncStateDir,
		"daemon", "--log-format", "text",
		"--route-socket", route, "--peer-socket", peerSocket, "--mcp-addr", "127.0.0.1:0",
	}, &out, &out)

	if code != systemd.ExitIncompatibleState {
		t.Fatalf("exit status %d, want %d; output:\n%s",
			code, systemd.ExitIncompatibleState, out.String())
	}

	if !strings.Contains(out.String(), "newer than this ladulas-sync knows") {
		t.Errorf("refusal not explained:\n%s", out.String())
	}
}

func TestSystemdUnit(t *testing.T) {
	var out bytes.Buffer

	code := cli.Main(t.Context(), []string{
		"psync", "--state-dir", "/srv/psync", "systemd", "unit", "--exec", "/usr/bin/psync",
	}, &out, &out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}

	if !strings.Contains(out.String(), "\nExecStart=/usr/bin/psync --state-dir=/srv/psync daemon\n") {
		t.Errorf("unexpected unit:\n%s", out.String())
	}
}
