// Command ladulas-broker runs what a requester asks this machine to run — a
// published command, or a published MCP server (decision BG) — as the operator, after asking ladulasd (decision BD).
//
// It is a process of its own, and a user unit of its own, for decision Z's
// reason: what it runs is chosen by somebody else, with the operator's
// credentials, and none of that belongs in the address space that holds the
// store's key. It holds no key and no secret, and every run is decided by
// ladulasd's engine first; a sealed or absent ladulasd decides nothing, so
// nothing runs.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/version"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

func main() {
	cmd := &cli.Command{
		Name:    "ladulas-broker",
		Usage:   "run published commands for paired machines, as ladulasd decides",
		Version: version.String(),
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "config-dir",
				Usage:   "Ladulås's configuration directory; the commands are in its broker/",
				Sources: cli.EnvVars("LADULAS_CONFIG_DIR"),
			},
			&cli.StringFlag{
				Name:    "control-socket",
				Usage:   "ladulasd's control socket, which decides every run",
				Sources: cli.EnvVars("LADULAS_SOCK"),
			},
			&cli.StringFlag{
				Name:    "socket",
				Usage:   "where the broker listens",
				Sources: cli.EnvVars(localapi.BrokerSocketEnv),
			},
			&cli.StringFlag{
				Name: "sync-socket",
				Usage: "ladulas-sync's local API, which places a requester's project on this " +
					"machine; the default when empty",
			},
		},
		Action: run,
	}

	if err := cmd.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "ladulas-broker: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd *cli.Command) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	configDir := cmd.String("config-dir")
	if configDir == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("find the configuration directory: %w", err)
		}

		configDir = filepath.Join(dir, "ladulas")
	}

	name, err := os.Hostname()
	if err != nil {
		name = "this machine"
	}

	controlSocket := cmd.String("control-socket")
	control := localapi.NewClient(controlSocket).Control()
	service := broker.NewService(filepath.Join(configDir, "broker"), control, name)
	service.Log = log
	service.RemoteMCP = localapi.NewStreamingControlClient(controlSocket).RemoteMCPSession

	// A requester's working directory is its project, placed on this
	// machine by its own ladulas-sync (decision BK).
	syncSocket := cmd.String("sync-socket")
	if syncSocket == "" {
		syncSocket = localapi.DefaultSyncSocketPath()
	}

	service.Projects = syncapp.Locator{Backend: syncapp.NewBackend(syncSocket)}

	mux := http.NewServeMux()
	path, handler := ladulasv1connect.NewBrokerServiceHandler(service,
		connect.WithReadMaxBytes(2*broker.MaxStdin))
	mux.Handle(path, handler)

	socket := cmd.String("socket")
	if socket == "" {
		socket = localapi.DefaultBrokerSocketPath()
	}

	return localapi.ServeUnix(ctx, socket, mux, log)
}
