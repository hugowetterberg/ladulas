//go:build !gui

package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/observe"
)

// errNoGUI is what `ladulas gui` says in a build without the desktop
// application in it: the prebuilt headless package, `make install-headless`,
// and any plain `go build`.
//
// The application is behind a build tag because Fyne's GL driver needs cgo and
// the GL, X11 and Wayland headers at compile time, and a machine with no
// display — a headless box, or a CI runner — should still build and test
// everything else, the window's own logic included (internal/desktop and
// internal/desktopui carry no tag).
var errNoGUI = errors.New(
	"this build has no desktop GUI; rebuild with -tags gui, or run `ladulas agent` " +
		"to approve at the terminal")

// runShell reports that there is no desktop application to run.
func runShell(context.Context, *localapi.Client, *slog.Logger, *observe.Server) error {
	return errNoGUI
}
