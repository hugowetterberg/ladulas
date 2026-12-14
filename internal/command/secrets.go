package command

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"
	"golang.org/x/term"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/resolve"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Env files and the local:// secrets (decision BD): what ttrun did, with the
// store and the decision in ladulasd.

// DefaultEnvFile is the env file read when none is named. It keeps ttrun's
// name: colleagues' repositories commit it, and it describes the project, not
// the tool reading it.
const DefaultEnvFile = "ttrun.env"

func envFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "env",
			Aliases: []string{"e"},
			Usage:   "env file to read",
			Value:   DefaultEnvFile,
		},
		&cli.StringFlag{
			Name:    "profile",
			Aliases: []string{"p"},
			Usage:   "the profile for configuration overrides and variables",
		},
	}
}

func runCommand() *cli.Command {
	return &cli.Command{
		Name:      "run",
		Usage:     "run a command with an env file's secrets resolved into its environment",
		ArgsUsage: "-- command [args...]",
		Description: "The env file's {{local://…}}, {{vault://…}} and {{api://…}} " +
			"references are resolved by ladulasd once the request is approved — " +
			"by a tool rule or by a person — and handed to the command and nothing " +
			"else. Nothing derived from a value is written to disk.",
		Flags: append(envFlags(), &cli.BoolFlag{
			Name:  "debug",
			Usage: "print the resolved variables' names and references, not values, and exit",
		}),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			args := cmd.Args().Slice()
			if len(args) == 0 && !cmd.Bool("debug") {
				return errors.New("name a command to run: ladulas run -- command [args...]")
			}

			return runWithEnv(ctx, cmd, args, cmd.Bool("debug"))
		},
	}
}

func runWithEnv(ctx context.Context, cmd *cli.Command, args []string, debug bool) error {
	command := "(none)"
	if len(args) > 0 {
		command = args[0]
	}

	var argv []string
	if len(args) > 1 {
		argv = args[1:]
	}

	vars, err := resolveEnvFile(ctx, cmd, cmd.String("env"), command, argv)
	if err != nil {
		return err
	}

	if debug {
		for _, v := range vars {
			fmt.Printf("%s\t%s\n", v.GetName(), strings.Join(v.GetRefs(), " "))
		}

		return nil
	}

	env := os.Environ()
	for _, v := range vars {
		env = append(env, v.GetName()+"="+v.GetValue())
	}

	return execChild(args, env)
}

// resolveEnvFile asks ladulasd to resolve an env file for a command, and says
// why not when it would not.
func resolveEnvFile(
	ctx context.Context, cmd *cli.Command, path, command string, argv []string,
) ([]*ladulasv1.ResolvedVariable, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the env file: %w", err)
	}

	return resolveEnvBytes(ctx, cmd, data, path, command, argv, false)
}

func resolveEnvBytes(
	ctx context.Context, cmd *cli.Command, data []byte, path, command string, argv []string,
	reveal bool,
) ([]*ladulasv1.ResolvedVariable, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("find the working directory: %w", err)
	}

	if path != "" && !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}

	environ := make(map[string]string)

	for _, name := range []string{"VAULT_ADDR", "TTRUN_PROFILE"} {
		if value, ok := os.LookupEnv(name); ok {
			environ[name] = value
		}
	}

	client := controlClient(cmd)

	resp, err := client.Control().ResolveEnv(ctx, connect.NewRequest(&ladulasv1.ResolveEnvRequest{
		EnvFile:     data,
		EnvFilePath: path,
		Profile:     cmd.String("profile"),
		Environ:     environ,
		Command:     command,
		Argv:        argv,
		Cwd:         cwd,
		Reveal:      reveal,
	}))
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", filepath.Base(path), err)
	}

	for _, w := range resp.Msg.GetWarnings() {
		fmt.Fprintln(os.Stderr, w)
	}

	if resp.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		reason := resp.Msg.GetReason()
		if reason == "" {
			reason = strings.ToLower(strings.TrimPrefix(
				resp.Msg.GetSource().String(), "DECISION_SOURCE_"))
		}

		return nil, fmt.Errorf("the resolution was refused: %s", reason)
	}

	return resp.Msg.GetVariables(), nil
}

// execChild runs the command with env, forwarding signals, and exits with the
// child's status — or 128 plus the signal that killed it, as a shell would.
func execChild(args []string, env []string) error {
	//nolint:gosec // running the caller's command is what `run` is for.
	child := exec.Command(args[0], args[1:]...)
	child.Stdin = os.Stdin
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	child.Env = env

	if err := child.Start(); err != nil {
		return fmt.Errorf("start %s: %w", args[0], err)
	}

	signals := make(chan os.Signal, 1)

	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP,
		syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2)

	go func() {
		for sig := range signals {
			_ = child.Process.Signal(sig)
		}
	}()

	err := child.Wait()

	signal.Stop(signals)
	close(signals)

	var exitErr *exec.ExitError

	switch {
	case err == nil:
		return nil
	case errors.As(err, &exitErr):
		code := exitErr.ExitCode()

		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			code = 128 + int(status.Signal())
		}

		return cli.Exit("", code)
	default:
		return fmt.Errorf("wait for %s: %w", args[0], err)
	}
}

func secretsCommand() *cli.Command {
	return &cli.Command{
		Name:  "secrets",
		Usage: "the local:// secrets, the env-file configuration and profiles",
		Description: "The secrets live in the Ladulås store, so a sealed instance " +
			"resolves nothing. Reading one back is a resolution and is decided " +
			"like one; storing, listing and removing are not.",
		Commands: []*cli.Command{
			{
				Name:      "set",
				Usage:     "store a secret, read from the terminal or standard input",
				ArgsUsage: "<name>",
				Action:    runSecretSet,
			},
			{
				Name:      "get",
				Usage:     "print a secret, on a trusted machine; decided as a resolution of that one reference",
				ArgsUsage: "<name>",
				Action:    runSecretGet,
			},
			{
				Name:      "ls",
				Aliases:   []string{"list"},
				Usage:     "list the secrets' names",
				ArgsUsage: "[prefix]",
				Action:    runSecretList,
			},
			{
				Name:      "rm",
				Usage:     "remove a secret",
				ArgsUsage: "<name>",
				Action:    runSecretRemove,
			},
			{
				Name: "strict",
				Usage: "list the strict marks, mark a secret, a folder (ending in /) or a " +
					"vault:// path or folder strict, or with --off ask a person to lift a mark",
				Description: "A strict secret is handed over only when a person says so: no " +
					"rule answers a request that names it, and deny rules still do. A " +
					"folder covers every secret below it. Marking takes effect at once; " +
					"--off is a request a person approves, and this waits for the answer.\n\n" +
					"A vault:// target marks a Vault path, \"vault://secret/prod/db\", or " +
					"a folder of them, \"vault://secret/prod/\", at one Vault address: " +
					"--vault-addr, or the configured default-vault-addr. A field " +
					"(#field) is dropped: a mark is on the path. --seen lists the Vault " +
					"paths resolutions here have read, which are what there is to mark.",
				ArgsUsage: "[<name> | <folder>/ | vault://<path>[/]]",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "off", Usage: "ask for the mark to be lifted"},
					&cli.DurationFlag{Name: "timeout", Usage: "how long to wait for the answer to --off (default: the signing budget)"},
					&cli.StringFlag{Name: "vault-addr", Usage: "the Vault address a vault:// mark is scoped to (default: the configured default-vault-addr)"},
					&cli.BoolFlag{Name: "seen", Usage: "list the Vault paths resolutions here have read"},
					&cli.BoolFlag{Name: "forget", Usage: "forget seen Vault paths: a path, a folder/, or vault:// for everything at the address; marks are kept"},
				},
				Action: runSecretStrict,
			},
			{
				Name:      "configure",
				Usage:     "set default-vault-addr, cache or api-endpoint-template, globally or for --profile",
				ArgsUsage: "<key> <value>",
				Flags:     []cli.Flag{&cli.StringFlag{Name: "profile", Aliases: []string{"p"}}},
				Action:    runSecretsConfigure,
			},
			{
				Name:  "profile",
				Usage: "manage profile variables and api:// endpoint overrides",
				Commands: []*cli.Command{
					{
						Name:      "set",
						Usage:     "set a variable in a profile",
						ArgsUsage: "<profile> <key> <value>",
						Action:    runProfileSet,
					},
					{
						Name:      "api-endpoint",
						Usage:     "set or clear a profile's api:// endpoint override",
						ArgsUsage: "<profile> <api> <url>   (--clear <profile> <api> to remove)",
						Flags:     []cli.Flag{&cli.BoolFlag{Name: "clear"}},
						Action:    runProfileAPIEndpoint,
					},
				},
			},
			{
				Name:      "direnv",
				Usage:     "print export statements for direnv; `direnv hook` prints use_ttrun",
				ArgsUsage: "[envfile] | hook",
				Flags:     []cli.Flag{&cli.StringFlag{Name: "profile", Aliases: []string{"p"}}},
				Action:    runDirenv,
			},
			{
				Name:   "imports",
				Usage:  "what the first unlock brought in from ttrun and docat, and the pairings to make again",
				Action: runSecretsImports,
			},
			{
				Name:  "pull",
				Usage: "kept for ttrun's sake: the Vault cache is ladulasd's and fills as it is used",
				Action: func(context.Context, *cli.Command) error {
					fmt.Fprintln(os.Stderr, "nothing to pull: ladulasd caches what it "+
						"fetches from Vault while it runs, when the cache setting is on")

					return nil
				},
			},
		},
	}
}

func oneArg(cmd *cli.Command, usage string) (string, error) {
	if cmd.Args().Len() != 1 {
		return "", fmt.Errorf("usage: %s", usage)
	}

	return cmd.Args().First(), nil
}

func runSecretSet(ctx context.Context, cmd *cli.Command) error {
	name, err := oneArg(cmd, "ladulas secrets set <name>")
	if err != nil {
		return err
	}

	value, err := readSecretValue(name)
	if err != nil {
		return err
	}

	client := controlClient(cmd)

	if _, err := client.Control().SetSecret(ctx, connect.NewRequest(
		&ladulasv1.SetSecretRequest{Name: name, Value: value})); err != nil {
		return fmt.Errorf("store %s: %w", name, err)
	}

	fmt.Fprintf(os.Stderr, "stored %s\n", name)

	return nil
}

// readSecretValue reads a value without echoing it from a terminal, or the
// first line of standard input from anything else.
func readSecretValue(name string) (string, error) {
	fd := int(os.Stdin.Fd()) //nolint:gosec // a file descriptor fits an int.

	if term.IsTerminal(fd) {
		fmt.Fprintf(os.Stderr, "value for %s: ", name)

		raw, err := term.ReadPassword(fd)

		fmt.Fprintln(os.Stderr)

		if err != nil {
			return "", fmt.Errorf("read the value: %w", err)
		}

		return string(raw), nil
	}

	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("read the value: %w", err)
	}

	return strings.TrimRight(line, "\r\n"), nil
}

func runSecretGet(ctx context.Context, cmd *cli.Command) error {
	name, err := oneArg(cmd, "ladulas secrets get <name>")
	if err != nil {
		return err
	}

	data := []byte("SECRET={{local://" + name + "}}\n")

	// A reveal: the value is printed for the person here, which only a
	// trusted machine may ask for (decision CB).
	vars, err := resolveEnvBytes(ctx, cmd, data, "", "ladulas secrets get", []string{name}, true)
	if err != nil {
		return err
	}

	for _, v := range vars {
		fmt.Println(v.GetValue())
	}

	return nil
}

func runSecretList(ctx context.Context, cmd *cli.Command) error {
	client := controlClient(cmd)

	resp, err := client.Control().ListSecrets(ctx, connect.NewRequest(
		&ladulasv1.ListSecretsRequest{Prefix: cmd.Args().First()}))
	if err != nil {
		return fmt.Errorf("list the secrets: %w", err)
	}

	for _, name := range resp.Msg.GetNames() {
		fmt.Println(name)
	}

	return nil
}

func runSecretRemove(ctx context.Context, cmd *cli.Command) error {
	name, err := oneArg(cmd, "ladulas secrets rm <name>")
	if err != nil {
		return err
	}

	client := controlClient(cmd)

	if _, err := client.Control().DeleteSecret(ctx, connect.NewRequest(
		&ladulasv1.DeleteSecretRequest{Name: name})); err != nil {
		return fmt.Errorf("remove %s: %w", name, err)
	}

	return nil
}

func secretsConfigDir(cmd *cli.Command) string {
	return ConfigFromFlags(cmd).SecretsConfigDir()
}

func parseCache(value string) (bool, error) {
	switch value {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("cache is %q or %q, not %q", "true", "false", value)
	}
}

func runSecretsConfigure(_ context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() != 2 {
		return errors.New("usage: ladulas secrets configure <key> <value>")
	}

	key, value := cmd.Args().Get(0), cmd.Args().Get(1)
	dir := secretsConfigDir(cmd)

	if profile := cmd.String("profile"); profile != "" {
		return configureProfile(dir, profile, key, value)
	}

	cfg, err := resolve.LoadConfig(dir)
	if err != nil {
		return err
	}

	switch key {
	case "default-vault-addr":
		cfg.DefaultVaultAddr = value
	case "cache":
		if cfg.Cache, err = parseCache(value); err != nil {
			return err
		}
	case "api-endpoint-template":
		cfg.APIEndpointTemplate = value
	case "remote", "listen":
		return fmt.Errorf("%s was ttrun's SSH server's, which is gone: a trusted "+
			"machine serves resolutions over the Ladulås peer channel", key)
	default:
		return fmt.Errorf("unknown configuration key %q", key)
	}

	return resolve.SaveConfig(dir, cfg)
}

func configureProfile(dir, name, key, value string) error {
	profiles, err := resolve.LoadProfiles(dir)
	if err != nil {
		return err
	}

	p := profiles[name]

	switch key {
	case "default-vault-addr":
		p.Config.VaultAddr = value
	case "cache":
		on, err := parseCache(value)
		if err != nil {
			return err
		}

		p.Config.Cache = &on
	case "api-endpoint-template":
		p.Config.APIEndpointTemplate = value
	default:
		return fmt.Errorf("unknown configuration key %q", key)
	}

	profiles[name] = p

	return resolve.SaveProfiles(dir, profiles)
}

func runProfileSet(_ context.Context, cmd *cli.Command) error {
	if cmd.Args().Len() != 3 {
		return errors.New("usage: ladulas secrets profile set <profile> <key> <value>")
	}

	dir := secretsConfigDir(cmd)

	profiles, err := resolve.LoadProfiles(dir)
	if err != nil {
		return err
	}

	name := cmd.Args().Get(0)

	p := profiles[name]
	if p.Variables == nil {
		p.Variables = make(map[string]string)
	}

	p.Variables[cmd.Args().Get(1)] = cmd.Args().Get(2)
	profiles[name] = p

	return resolve.SaveProfiles(dir, profiles)
}

func runProfileAPIEndpoint(_ context.Context, cmd *cli.Command) error {
	clearIt := cmd.Bool("clear")
	args := cmd.Args().Slice()

	switch {
	case clearIt && len(args) != 2:
		return errors.New("usage: ladulas secrets profile api-endpoint --clear <profile> <api>")
	case !clearIt && len(args) != 3:
		return errors.New("usage: ladulas secrets profile api-endpoint <profile> <api> <url>")
	}

	name, api := args[0], args[1]

	if api == "" || strings.ContainsAny(api, "/{}") {
		return fmt.Errorf("an api name is not empty and has no '/', '{' or '}': %q", api)
	}

	dir := secretsConfigDir(cmd)

	profiles, err := resolve.LoadProfiles(dir)
	if err != nil {
		return err
	}

	p := profiles[name]

	if clearIt {
		if _, ok := p.Config.APIEndpoints[api]; !ok {
			return fmt.Errorf("profile %q has no override for %q", name, api)
		}

		delete(p.Config.APIEndpoints, api)

		if len(p.Config.APIEndpoints) == 0 {
			p.Config.APIEndpoints = nil
		}
	} else {
		if p.Config.APIEndpoints == nil {
			p.Config.APIEndpoints = make(map[string]string)
		}

		p.Config.APIEndpoints[api] = args[2]
	}

	profiles[name] = p

	return resolve.SaveProfiles(dir, profiles)
}

// DirenvHook is the use_ttrun function direnv's stdlib extension takes. It
// still calls `ttrun`, which is a link to this binary, so a hook installed
// before the merge and one installed after are the same hook.
const DirenvHook = `use_ttrun() {
  watch_file "${1:-ttrun.env}"
  eval "$(ttrun direnv "$@")"
}
`

func runDirenv(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()

	if len(args) > 0 && args[0] == "hook" {
		fmt.Print(DirenvHook)

		return nil
	}

	path := DefaultEnvFile

	switch len(args) {
	case 0:
	case 1:
		path = args[0]
	default:
		return errors.New("usage: ladulas secrets direnv [envfile]")
	}

	vars, err := resolveEnvFile(ctx, cmd, path, "direnv", nil)
	if err != nil {
		return err
	}

	for _, v := range vars {
		fmt.Printf("export %s=%s\n", v.GetName(), shellQuote(v.GetValue()))
	}

	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func runSecretsImports(ctx context.Context, cmd *cli.Command) error {
	client := controlClient(cmd)

	resp, err := client.Control().CredentialImports(ctx, connect.NewRequest(
		&ladulasv1.CredentialImportsRequest{}))
	if err != nil {
		return fmt.Errorf("read the imports: %w", err)
	}

	if len(resp.Msg.GetImports()) == 0 {
		fmt.Println("nothing has been imported: no ttrun or docat state was found at an unlock")

		return nil
	}

	for _, rec := range resp.Msg.GetImports() {
		fmt.Printf("%s, %s\n", rec.GetSource(), rec.GetAt().AsTime().Local().Format("2006-01-02 15:04"))

		for _, line := range rec.GetImported() {
			fmt.Printf("  imported  %s\n", line)
		}

		for _, line := range rec.GetLeft() {
			fmt.Printf("  left      %s\n", line)
		}

		for _, line := range rec.GetOldPairings() {
			fmt.Printf("  re-pair   %s\n", line)
		}
	}

	return nil
}

// runSecretStrict lists, sets or asks to lift a strict mark (decision BP).
func runSecretStrict(ctx context.Context, cmd *cli.Command) error {
	control := controlClient(cmd).Control()
	target := cmd.Args().First()

	if cmd.Bool("seen") {
		resp, err := control.SeenVaultPaths(ctx, connect.NewRequest(&ladulasv1.SeenVaultPathsRequest{}))
		if err != nil {
			return fmt.Errorf("list the Vault paths: %w", err)
		}

		if len(resp.Msg.GetPaths()) == 0 {
			fmt.Println("No Vault path has been read here.")
		}

		for _, p := range resp.Msg.GetPaths() {
			fmt.Printf("%s\tvault://%s\t%s\n", p.GetVaultAddr(), p.GetPath(),
				p.GetLastSeen().AsTime().Local().Format("2006-01-02 15:04"))
		}

		return nil
	}

	if cmd.Bool("forget") {
		return forgetSeenVaultPaths(ctx, cmd, target)
	}

	if target == "" {
		if cmd.Bool("off") {
			return errors.New("say which mark to lift: ladulas secrets strict --off <name|folder/>")
		}

		resp, err := control.StrictSecrets(ctx, connect.NewRequest(&ladulasv1.StrictSecretsRequest{}))
		if err != nil {
			return fmt.Errorf("list the strict marks: %w", err)
		}

		printStrictMarks(resp.Msg)

		return nil
	}

	req := &ladulasv1.SetSecretStrictRequest{
		Target: target, Strict: !cmd.Bool("off"), VaultAddr: cmd.String("vault-addr"),
	}
	if d := cmd.Duration("timeout"); d > 0 {
		req.Timeout = durationpb.New(d)
	}

	if !req.GetStrict() {
		fmt.Fprintf(os.Stderr, "Asking for strict to be lifted from %s; a person decides.\n", target)
	}

	resp, err := control.SetSecretStrict(ctx, connect.NewRequest(req))
	if err != nil {
		return fmt.Errorf("strict %s: %w", target, err)
	}

	if resp.Msg.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		reason := resp.Msg.GetReason()
		if reason == "" {
			reason = "refused"
		}

		return cli.Exit(fmt.Sprintf("%s stays strict: %s", target, reason), 1)
	}

	printStrictMarks(resp.Msg.GetMarks())

	return nil
}

// forgetSeenVaultPaths drops seen Vault paths from the list. The marks
// stay, so nothing a mark covers becomes less strict.
func forgetSeenVaultPaths(ctx context.Context, cmd *cli.Command, target string) error {
	if !strings.HasPrefix(target, "vault://") {
		return errors.New("say what to forget: ladulas secrets strict --forget vault://<path|folder/> " +
			"[--vault-addr …], or vault:// for everything seen at the address")
	}

	resp, err := controlClient(cmd).Control().ForgetSeenVaultPaths(ctx, connect.NewRequest(
		&ladulasv1.ForgetSeenVaultPathsRequest{VaultAddr: cmd.String("vault-addr"), Path: target}))
	if err != nil {
		return fmt.Errorf("forget %s: %w", target, err)
	}

	fmt.Printf("Forgot %d seen Vault path(s). Strict marks are unchanged.\n", resp.Msg.GetForgotten())

	return nil
}

func printStrictMarks(marks *ladulasv1.StrictSecretsResponse) {
	if len(marks.GetFolders()) == 0 && len(marks.GetNames()) == 0 && len(marks.GetVault()) == 0 {
		fmt.Println("Nothing is strict.")

		return
	}

	for _, folder := range marks.GetFolders() {
		fmt.Printf("%s\t(folder: everything below it)\n", folder)
	}

	for _, name := range marks.GetNames() {
		fmt.Println(name)
	}

	for _, m := range marks.GetVault() {
		if strings.HasSuffix(m.GetPath(), "/") {
			fmt.Printf("vault://%s\tat %s (folder: every path below it)\n", m.GetPath(), m.GetVaultAddr())
		} else {
			fmt.Printf("vault://%s\tat %s\n", m.GetPath(), m.GetVaultAddr())
		}
	}
}
