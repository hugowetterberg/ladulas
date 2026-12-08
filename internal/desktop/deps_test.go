package desktop_test

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNoGUIToolkitOutsideTheShell: the daemon, the signing helper, the
// untagged command line, the desktop's logic and pkg/ stay pure Go. None of
// them may reach Fyne or GL, whose cgo and display libraries belong to the
// tagged `ladulas gui` build alone — a daemon that links a GUI toolkit is a
// daemon that needs X11 headers to build and a renderer's attack surface to
// run (decision Z).
func TestNoGUIToolkitOutsideTheShell(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}

	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}

	const module = "github.com/hugowetterberg/ladulas/"

	cmd := exec.CommandContext(t.Context(), gobin, "list", "-deps",
		"-f", "{{if .DepOnly}}{{else}}== {{end}}{{.ImportPath}}",
		module+"cmd/ladulasd",
		module+"cmd/ladulas-sign",
		module+"cmd/ladulas",
		module+"internal/desktop",
		module+"internal/frontend",
		module+"pkg/...")
	cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0")

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}

	roots := 0

	for line := range strings.Lines(string(out)) {
		dep := strings.TrimSpace(line)

		if root, ok := strings.CutPrefix(dep, "== "); ok {
			roots++
			dep = root
		}

		if strings.HasPrefix(dep, "fyne.io/") || strings.HasPrefix(dep, "github.com/go-gl/") {
			t.Errorf("a GUI toolkit is reachable from outside the shell: %s", dep)
		}
	}

	// cmd/ladulasd, cmd/ladulas-sign, cmd/ladulas, internal/desktop,
	// internal/frontend and at least one package under pkg/.
	if roots < 6 {
		t.Errorf("go list named %d packages; the check covered less than it says", roots)
	}
}
