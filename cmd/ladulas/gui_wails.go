//go:build !fyne

package main

import (
	"context"
	"log/slog"

	"github.com/hugowetterberg/ladulas/internal/gui"
	"github.com/hugowetterberg/ladulas/internal/localapi"
)

// runShell is the Wails shell with `-tags gui`, and the stub that refuses
// without it. It is the default until the Fyne shell replaces it.
func runShell(ctx context.Context, client *localapi.Client, logger *slog.Logger) error {
	return gui.Run(ctx, client, logger)
}
