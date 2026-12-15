//go:build gui

package main

import (
	"context"
	"log/slog"

	fyneapp "fyne.io/fyne/v2/app"

	"github.com/hugowetterberg/ladulas/internal/desktopui"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/observe"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
)

// appID identifies the application to the desktop: the Wayland app id,
// Fyne's preferences directory, the desktop entry's file name and its
// StartupWMClass all use it. It matches the Android package.
const appID = "nu.wetterberg.ladulas"

// runShell is the desktop application, drawn with Fyne (decision BB). This is
// the only file in the module that imports Fyne's GL driver, and the only one
// behind the `gui` tag: internal/desktop and internal/desktopui carry no tag,
// so `go test ./...` and the linter cover the whole UI and only this file
// needs cgo and the GL headers.
//
// It runs on the goroutine main started, and has to: the driver locks that
// goroutine to the main OS thread when it is imported, and its loop must run
// there (desktopui.Run). urfave/cli calls an action on the goroutine it was
// run from, so nothing between main and here may move it.
func runShell(
	ctx context.Context, client *localapi.Client, logger *slog.Logger, debug *observe.Server,
) error {
	// The claim comes first, before the toolkit is started: a second
	// launch asks the first to show Home and has nothing left to do.
	handover, first, err := desktopui.Claim(logger)
	if err != nil {
		return err
	}

	if !first {
		logger.Info("the desktop application is already running; asked it to show its window")

		return nil
	}

	defer func() {
		if err := handover.Close(); err != nil {
			logger.Debug("could not give up the session", "error", err.Error())
		}
	}()

	// The debug port is bound only by the launch that won the claim. A nil
	// server, the default, does nothing here.
	if err := debug.Listen(); err != nil {
		return err
	}

	serving, stopServing := context.WithCancel(ctx)
	served := make(chan struct{})

	go func() {
		defer close(served)

		if err := debug.Serve(serving); err != nil {
			logger.Warn("the debug listener stopped", "error", err.Error())
		}
	}()

	defer func() {
		stopServing()
		<-served
	}()

	// psync's window is now the Sync page; its preferences come across
	// once (step 4 of one Ladulås).
	psyncPrefs, err := appui.PsyncPreferencesPath()
	if err != nil {
		logger.Debug("no configuration directory for psync's preferences", "error", err.Error())
	}

	return desktopui.Run(ctx, fyneapp.NewWithID(appID), desktopui.Options{
		Client:           client,
		Handover:         handover,
		Logger:           logger,
		PsyncPreferences: psyncPrefs,
	})
}
