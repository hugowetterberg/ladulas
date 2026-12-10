package mcpserver

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
)

func TestLocate(t *testing.T) {
	folders := []index.Folder{
		{ID: 1, FolderID: "projects", Path: "/home/u/Projects"},
		{ID: 2, FolderID: "nested", Path: "/home/u/Projects/big/sub"},
	}

	cases := map[string]string{
		"/home/u/Projects/psync":               "projects psync ",
		"/home/u/Projects/psync/":              "projects psync ",
		"/home/u/Projects/psync/cmd/main.go":   "projects psync cmd/main.go",
		"/home/u/Projects/big/sub/inner/x":     "nested inner x",
		"/home/u/Projects":                     "error",
		"/home/u/Projects/.psync/trash":        "error",
		"/home/u/Projectsx/a":                  "error",
		"/home/u/Projects/p/.GIT/hooks/commit": "error",
		"/elsewhere":                           "error",
	}

	for in, want := range cases {
		loc, err := resolvePath(folders, in)

		got := "error"
		if err == nil {
			got = loc.Folder.FolderID + " " + loc.Project + " " + loc.Rel
		}

		if got != want {
			t.Errorf("%s: got %q, want %q (err %v)", in, got, want, err)
		}
	}
}

func TestAllowedHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1:8485":   true,
		"localhost:8485":   true,
		"LOCALHOST:8485":   true,
		"[::1]:8485":       true,
		"127.0.0.2:8485":   true,
		"127.0.0.1:8486":   false,
		"127.0.0.1":        false,
		"evil.test:8485":   false,
		"localhost.:8485":  false,
		"10.0.0.1:8485":    false,
		"localhost.evil:1": false,
	} {
		if got := allowedHost(host, "8485"); got != want {
			t.Errorf("allowedHost(%q) = %v", host, got)
		}
	}
}
