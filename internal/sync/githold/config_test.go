package githold_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/githold"
)

func TestConfigChanges(t *testing.T) {
	before := "[core]\n\tbare = false\n\tfilemode = true\n[remote \"origin\"]\n\turl = a\n"
	after := "[core]\n\tbare = false\n\tsshCommand = evil\n[remote \"origin\"]\n\turl = b\n" +
		"[alias]\n\tst = !rm -rf ~\n[filter \"lfs\"]\n\tsmudge = x\n"

	got := map[string]bool{}

	for _, c := range githold.ConfigChanges(before, after) {
		got[c.GetKey()] = c.GetRunsSomething()
	}

	want := map[string]bool{
		"core.filemode":     false,
		"core.sshcommand":   true,
		"remote.origin.url": false,
		"alias.st":          true,
		"filter.lfs.smudge": true,
	}

	if len(got) != len(want) {
		t.Fatalf("changes %v, want %v", got, want)
	}

	for k, runs := range want {
		if r, ok := got[k]; !ok || r != runs {
			t.Errorf("%s: got %v (present %v), want %v", k, r, ok, runs)
		}
	}
}

func TestRunsSomething(t *testing.T) {
	for key, want := range map[string]bool{
		"core.fsmonitor":              true,
		"core.hooksPath":              true,
		"includeIf.gitdir:~/.path":    true,
		"diff.pdf.textconv":           true,
		"credential.https://x.helper": true,
		"user.email":                  false,
		"core.autocrlf":               false,
	} {
		if got := githold.RunsSomething(key); got != want {
			t.Errorf("%s: %v, want %v", key, got, want)
		}
	}
}
