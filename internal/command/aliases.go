package command

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/hugowetterberg/ladulas/internal/version"
)

// The names this binary answers to besides its own (one-ladulas, decision BD).
//
// ttrun and docat are installed as links to `ladulas`, and the name it was run
// as picks the command tree: `ttrun -- go run ./cmd/…` in every TT project,
// the use_ttrun direnv hook and the docat agent rule keep working unchanged.
// The aliases cover the commands that still mean something; the ones whose job
// moved — `ttrun serve`, `docat hpc` — say where it went rather than failing
// as an unknown verb, since a person typing one has a habit, not a typo.

// AliasFor returns the command tree for the name the binary was run as, or nil
// when it was run as itself.
func AliasFor(argv0 string) *cli.Command {
	switch strings.TrimSuffix(filepath.Base(argv0), ".exe") {
	case "ttrun":
		return ttrunAlias()
	case "docat":
		return docatAlias()
	default:
		return nil
	}
}

// moved is a verb whose job went somewhere else.
func moved(name, usage, where string) *cli.Command {
	return &cli.Command{
		Name:            name,
		Usage:           usage,
		SkipFlagParsing: true,
		HideHelp:        true,
		Action: func(context.Context, *cli.Command) error {
			return cli.Exit(where, 2)
		},
	}
}

func subcommand(parent *cli.Command, name string) *cli.Command {
	for _, c := range parent.Commands {
		if c.Name == name {
			return c
		}
	}

	panic("no subcommand " + name + " under " + parent.Name)
}

func ttrunAlias() *cli.Command {
	secrets := secretsCommand()

	flags := append(GlobalFlags(), envFlags()...)
	flags = append(flags,
		&cli.BoolFlag{
			Name:  "debug",
			Usage: "print the variables' names and references, not values, and exit",
		},
		&cli.BoolFlag{
			Name:    "verbose",
			Aliases: []string{"v"},
			Usage:   "accepted for ttrun's sake; ladulasd logs the Vault calls it makes",
		},
		&cli.StringFlag{
			Name:  "remote",
			Usage: "gone: a trusted machine resolves for this one over the Ladulås peer channel",
		},
	)

	run := runCommand()

	return &cli.Command{
		Name:    "ttrun",
		Usage:   "Ladulås under ttrun's name: run a command with an env file's secrets",
		Version: version.String(),
		Description: "ttrun is part of Ladulås now, and this is `ladulas` run as " +
			"`ttrun`. `ttrun -- cmd` is `ladulas run -- cmd`; the secret and " +
			"profile commands are `ladulas secrets …`.",
		Flags: flags,
		Commands: []*cli.Command{
			run,
			subcommand(secrets, "set"),
			subcommand(secrets, "get"),
			subcommand(secrets, "ls"),
			subcommand(secrets, "rm"),
			subcommand(secrets, "pull"),
			subcommand(secrets, "configure"),
			subcommand(secrets, "profile"),
			subcommand(secrets, "direnv"),
			moved("serve", "gone: see the message",
				"ttrun serve is gone: ladulasd resolves env files for the machines "+
					"paired with it, over the Ladulås peer channel, and asks before it "+
					"does. Pair the machine that asks with `ladulas pair`, and run "+
					"`ttrun -- cmd` there."),
			moved("export", "not carried yet",
				"ttrun export is not carried into Ladulås yet; the secrets are in "+
					"the Ladulås store, which `ladulas secrets ls` lists"),
			moved("import", "not carried yet",
				"ttrun import is not carried into Ladulås yet; `ladulas secrets set` "+
					"stores one secret at a time"),
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.String("remote") != "" {
				return cli.Exit("ttrun --remote is gone: a machine without the "+
					"secrets asks a paired trusted machine through Ladulås, "+
					"with no flag", 2)
			}

			args := cmd.Args().Slice()
			if len(args) == 0 && !cmd.Bool("debug") {
				return cli.ShowRootCommandHelp(cmd)
			}

			return runWithEnv(ctx, cmd, args, cmd.Bool("debug"))
		},
	}
}

func docatAlias() *cli.Command {
	return &cli.Command{
		Name:    "docat",
		Usage:   "Ladulås under docat's name",
		Version: version.String(),
		Description: "docat is part of Ladulås now, and this is `ladulas` run " +
			"as `docat`. `docat run` is `ladulas run`, `docat mcpserver` is `ladulas mcp serve`; " +
			"pairing is `ladulas pair`.",
		Flags: GlobalFlags(),
		Commands: []*cli.Command{
			runCommand(),
			execCommand(),
			statusCommand(),
			mcpServeCommand("mcpserver"),
			mcpInstallCommand("install"),
			moved("hpc", "gone: see the message",
				"docat hpc is gone (`docat hpc login` is `ladulas mcp login`): a trusted machine's ladulasd answers and "+
					"executes, with nothing to keep open. Requests reach the desktop "+
					"application, `ladulas tui` and the phone, and the rules are "+
					"`ladulas rules` (export and import for editing by hand) and the desktop's Rules page."),
			moved("cpc", "gone: see the message",
				"docat cpc is gone: an agent machine runs ladulasd, and what the "+
					"daemon did is the Ladulås peer channel. Pair it with a trusted "+
					"machine with `ladulas pair`."),
			moved("pair", "gone: see the message",
				"pairing is `ladulas pair` now; the trusted machine places the "+
					"new one in its tier"),
			moved("peers", "gone: see the message",
				"the paired machines are `ladulas peers`"),
			moved("chat", "gone: see the message",
				"docat chat is `ladulas chat` now, and a room is the synced project "+
					"the working directory is in, shared with the machines that sync "+
					"it: there is nothing to join or leave, and no room name to give. "+
					"`ladulas chat post -m …`, `monitor`, `log` and `rooms`."),
		},
		Action: Usage,
	}
}
