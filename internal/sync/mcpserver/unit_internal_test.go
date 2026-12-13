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
		"/home/u/Projects/ladulas":             "projects ladulas ",
		"/home/u/Projects/ladulas/":            "projects ladulas ",
		"/home/u/Projects/ladulas/cmd/main.go": "projects ladulas cmd/main.go",
		"/home/u/Projects/big/sub/inner/x":     "nested inner x",
		"/home/u/Projects":                     "projects . ",
		"/home/u/Projects/.ladulas-sync/trash": "error",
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
