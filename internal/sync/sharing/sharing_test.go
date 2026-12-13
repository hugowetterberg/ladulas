package sharing_test

import (
	"path/filepath"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/sharing"
)

func TestSuggestedPathMirrorsTheHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	for dir, want := range map[string]string{
		filepath.Join(home, "Projects"):        "~/Projects",
		filepath.Join(home, "src", "work"):     "~/src/work",
		home:                                   home,
		"/srv/shared":                          "/srv/shared",
		filepath.Join(filepath.Dir(home), "x"): filepath.Join(filepath.Dir(home), "x"),
	} {
		if got := sharing.SuggestedPath(dir); got != want {
			t.Errorf("SuggestedPath(%q) = %q, want %q", dir, got, want)
		}
	}

	for p, want := range map[string]string{
		"~/Projects":  filepath.Join(home, "Projects"),
		"/srv/shared": "/srv/shared",
		"~nobody/x":   "~nobody/x",
	} {
		got, err := sharing.ExpandHome(p)
		if err != nil || got != want {
			t.Errorf("ExpandHome(%q) = %q, %v; want %q", p, got, err, want)
		}
	}
}
