package command

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

// The name the binary runs as picks the tree, through a path and a link alike.
func TestAliasForPicksTheTreeByName(t *testing.T) {
	for argv0, want := range map[string]string{
		"/usr/bin/ttrun":              "ttrun",
		"docat":                       "docat",
		"/home/me/go/bin/ladulas":     "",
		"/home/me/go/bin/ladulas-gui": "",
	} {
		got := AliasFor(argv0)

		switch {
		case want == "" && got != nil:
			t.Errorf("%s: got the %s tree", argv0, got.Name)
		case want != "" && (got == nil || got.Name != want):
			t.Errorf("%s: want the %s tree, got %v", argv0, want, got)
		}
	}
}

// A verb whose job moved says where it went and exits non-zero, rather than
// being an unknown command.
func TestAMovedVerbSaysWhereItWent(t *testing.T) {
	for _, args := range [][]string{
		{"ttrun", "serve"},
		{"docat", "hpc", "rules", "list"},
	} {
		tree := AliasFor(args[0])

		var exitCode int

		tree.ExitErrHandler = func(_ context.Context, _ *cli.Command, err error) {
			var coder cli.ExitCoder
			if errors.As(err, &coder) {
				exitCode = coder.ExitCode()
			}
		}

		err := tree.Run(t.Context(), args)
		if err == nil || exitCode != 2 || !strings.Contains(err.Error(), "gone") {
			t.Errorf("%v: exit %d, %v", args, exitCode, err)
		}
	}
}
