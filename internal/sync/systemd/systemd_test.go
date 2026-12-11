package systemd_test

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/systemd"
)

func TestNotify(t *testing.T) {
	dir, err := os.MkdirTemp("", "ladulas-sync-notify") //nolint:usetesting // A unix socket path must fit in 107 bytes.
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = os.RemoveAll(dir) }()

	path := filepath.Join(dir, "notify")

	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	t.Setenv("NOTIFY_SOCKET", path)

	err = systemd.Notify("READY=1")
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))

	buf := make([]byte, 64)

	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}

	if got := string(buf[:n]); got != "READY=1" {
		t.Fatalf("got %q", got)
	}
}

func TestNotifyWithoutSocket(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")

	err := systemd.Notify("READY=1")
	if err != nil {
		t.Fatal(err)
	}
}
