package app_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNoGUIInDaemon: the daemon and CLI stay pure Go. Neither they nor
// the app's logic may depend on Fyne or GL; only internal/sync/appui and
// the desktop application that mounts it do.
func TestNoGUIInDaemon(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}

	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}

	for _, pkg := range []string{
		"github.com/hugowetterberg/ladulas/internal/sync/cli",
		"github.com/hugowetterberg/ladulas/internal/sync/service",
		"github.com/hugowetterberg/ladulas/internal/sync/app",
	} {
		cmd := exec.CommandContext(t.Context(), gobin, "list", "-deps", pkg)
		cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0")

		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list %s: %v\n%s", pkg, err, out)
		}

		for dep := range strings.Lines(string(out)) {
			dep = strings.TrimSpace(dep)

			if strings.HasPrefix(dep, "fyne.io/") || strings.HasPrefix(dep, "github.com/go-gl/") ||
				strings.HasSuffix(dep, "/internal/sync/appui") || strings.HasSuffix(dep, "/internal/desktopui") {
				t.Errorf("%s depends on %s", pkg, dep)
			}
		}
	}
}
