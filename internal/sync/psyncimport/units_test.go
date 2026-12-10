package psyncimport_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/psyncimport"
)

// TestSystemctl runs the real implementation against a stand-in systemctl
// that knows psync.service only, and records what it was asked.
func TestSystemctl(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	fake := filepath.Join(dir, "systemctl")

	script := `#!/bin/sh
echo "$@" >> ` + calls + `
if [ "$2" = list-unit-files ]; then
  [ "$4" = psync.service ] && echo "psync.service enabled enabled" && exit 0
  exit 1
fi
exit 0
`

	err := os.WriteFile(fake, []byte(script), 0o700) //nolint:gosec // an executable stand-in
	if err != nil {
		t.Fatal(err)
	}

	s := psyncimport.Systemctl{Command: fake}

	ok, err := s.Disable(t.Context(), "psync.service")
	if err != nil || !ok {
		t.Fatalf("psync.service: %v, %v", ok, err)
	}

	ok, err = s.Disable(t.Context(), "docat.service")
	if err != nil || ok {
		t.Fatalf("docat.service: %v, %v", ok, err)
	}

	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}

	want := "--user list-unit-files --no-legend psync.service\n" +
		"--user disable --now psync.service\n" +
		"--user list-unit-files --no-legend docat.service\n"
	if strings.TrimSpace(string(got)) != strings.TrimSpace(want) {
		t.Errorf("calls:\n%s", got)
	}
}
