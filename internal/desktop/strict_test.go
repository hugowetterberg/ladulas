package desktop_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
)

func TestStrictStateOwnAndInherited(t *testing.T) {
	marks := frontend.StrictMarks{
		Folders: []string{"tt/", "tt/prod/"},
		Names:   []string{"tt/prod/db", "github/token"},
	}

	cases := []struct {
		name string
		got  desktop.StrictState
		want desktop.StrictState
	}{
		{"own secret", desktop.SecretStrict(marks, "github/token"),
			desktop.StrictState{Target: "github/token", Own: true}},
		{"secret under folders", desktop.SecretStrict(marks, "tt/prod/db"),
			desktop.StrictState{Target: "tt/prod/db", Own: true, Via: "tt/"}},
		{"plain secret", desktop.SecretStrict(marks, "github/other"),
			desktop.StrictState{Target: "github/other"}},
		{"top folder", desktop.FolderStrict(marks, "tt"),
			desktop.StrictState{Target: "tt/", Own: true}},
		{"folder under a folder", desktop.FolderStrict(marks, "tt/prod"),
			desktop.StrictState{Target: "tt/prod/", Own: true, Via: "tt/"}},
		{"unmarked folder", desktop.FolderStrict(marks, "github"),
			desktop.StrictState{Target: "github/"}},
		{"prefix is not a folder", desktop.FolderStrict(frontend.StrictMarks{Folders: []string{"tt/"}}, "ttx"),
			desktop.StrictState{Target: "ttx/"}},
	}

	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, c.got, c.want)
		}
	}
}
