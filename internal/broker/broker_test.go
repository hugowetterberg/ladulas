package broker_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/broker"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A requested directory is allowed under a root and nowhere beside it, a
// symlink is judged by where it lands, and an inherited directory the command
// does not allow falls back to the default rather than being refused.
func TestResolveCwd(t *testing.T) {
	home := t.TempDir()
	projects := filepath.Join(home, "Projects")
	thing := filepath.Join(projects, "thing")
	old := filepath.Join(home, "Projects-old")

	for _, dir := range []string{thing, old} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink(home, filepath.Join(thing, "escape")); err != nil {
		t.Fatal(err)
	}

	cmd := broker.Command{CwdAllow: []string{"~/Projects/"}, CwdDefault: "~"}

	for _, tc := range []struct {
		requested string
		implicit  bool
		want      string
		refused   bool
	}{
		{requested: "", want: home},
		{requested: "~/Projects/thing", want: thing},
		{requested: thing, want: thing},
		{requested: "~/Projects-old", refused: true},
		{requested: "~/Projects/thing/escape", refused: true},
		{requested: "~/Projects-old", implicit: true, want: home},
	} {
		got, err := broker.ResolveCwd(cmd, home, tc.requested, tc.implicit)

		switch {
		case tc.refused && !errors.Is(err, broker.ErrCwdNotAllowed):
			t.Errorf("%q: want a refusal, got %q, %v", tc.requested, got, err)
		case !tc.refused && (err != nil || got != tc.want):
			t.Errorf("%q (implicit %v): got %q, %v, want %q", tc.requested, tc.implicit, got, err, tc.want)
		}
	}

	if _, err := broker.ResolveCwd(broker.Command{}, home, thing, false); !errors.Is(err, broker.ErrCwdNotAllowed) {
		t.Errorf("a command with no cwd_allow allowed a directory: %v", err)
	}
}

// Output is streamed, capped per stream with a flag, and a non-zero exit is
// the command's answer rather than an error; a command that cannot start is.
func TestRun(t *testing.T) {
	var out, errOut strings.Builder

	exit, err := broker.Run(context.Background(), broker.RunSpec{
		Command:        "sh",
		Args:           []string{"-c", "printf 0123456789; printf oops >&2; exit 3"},
		MaxOutputBytes: 4,
	}, func(stream broker.Stream, data []byte) error {
		if stream == broker.Stdout {
			out.Write(data)
		} else {
			errOut.Write(data)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if out.String() != "0123" || errOut.String() != "oops" || !exit.Truncated || exit.Code != 3 || exit.Error != "" {
		t.Errorf("stdout %q, stderr %q, exit %+v", out.String(), errOut.String(), exit)
	}

	exit, err = broker.Run(context.Background(), broker.RunSpec{Command: "/nonexistent/command"},
		func(broker.Stream, []byte) error { return nil })
	if err != nil || exit.Error == "" {
		t.Errorf("a command that cannot start: %+v, %v", exit, err)
	}
}

// A command runs with its configured environment, the references replaced
// by what ladulasd resolved and never passed on as themselves (decision BQ).
func TestRunWithConfiguredSecrets(t *testing.T) {
	env := broker.WithResolved(map[string]string{
		"PLAIN":    "x",
		"TOKEN":    "{{local://github/token}}",
		"UNSOLVED": "{{local://missing}}",
	}, []*ladulasv1.ResolvedVariable{
		{Name: "TOKEN", Value: "tok"},
		{Name: "NOT_CONFIGURED", Value: "smuggled"},
	})

	want := map[string]string{"PLAIN": "x", "TOKEN": "tok"}
	if !maps.Equal(env, want) {
		t.Errorf("env = %v, want %v", env, want)
	}

	var out strings.Builder

	_, err := broker.Run(context.Background(), broker.RunSpec{
		Command: "sh", Args: []string{"-c", `printf %s "$TOKEN"`}, Env: env,
	}, func(_ broker.Stream, data []byte) error {
		out.Write(data)

		return nil
	})
	if err != nil || out.String() != "tok" {
		t.Errorf("the run saw %q, %v", out.String(), err)
	}
}
