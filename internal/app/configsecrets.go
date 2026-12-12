package app

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/resolve"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The secrets a published server or command is configured with (decision
// BQ): an mcp.json entry's env and headers, and a commands.json entry's env,
// may reference secrets in the env file syntax. The broker that starts the
// server or runs the command holds no secret and cannot ask for one by
// name; it asks for a decision about the run or the session, and ladulasd
// reads the entry that decision names from its own copy of the broker's
// configuration, puts the entry's references on the card, and — once the
// request is approved, and only then — resolves those references and those
// alone, for the broker to use for that run or that session.
//
// So the broker can obtain the secrets of an entry somebody published, for
// a request somebody or a rule approved, and nothing else: not an
// arbitrary local:// name, not a Vault path it chose. The values cross the
// broker's channel and nothing else; they are never logged, never audited
// and never written down — the card and the audit carry the references.

// serversPath and commandsPath are the broker's files, as ladulasd reads
// them: the same directory the broker child is started on.
func (a *App) serversPath() string {
	return filepath.Join(a.Config.BrokerConfigDir(), broker.ServersFile)
}

func (a *App) commandsPath() string {
	return filepath.Join(a.Config.BrokerConfigDir(), broker.CommandsFile)
}

// configuredValues is what an approved request's configuration says to
// resolve: the entry's env and headers that reference something.
type configuredValues struct {
	env, headers map[string]string
}

func (c configuredValues) empty() bool {
	return len(c.env) == 0 && len(c.headers) == 0
}

// configuredSecrets reads the entry a tool-use request names, puts its
// references on the request as the card's account of what approving hands
// over, and returns the values to resolve once it is approved.
//
// What the asker sent in those fields is dropped first: the card says what
// this machine's configuration hands over, not what anybody claimed.
func (a *App) configuredSecrets(tool *ladulasv1.ToolUseRequest) (configuredValues, error) {
	tool.Secrets, tool.SecretHeaders = nil, nil
	tool.StrictRefs, tool.VaultAddr = nil, ""

	var out configuredValues

	switch {
	case tool.GetSessionOpen():
		// An opening is about the server, not a call in it: it is
		// named apart from every call a client could send, which
		// the broker refuses (broker.OpenMethod).
		tool.Method, tool.Tool, tool.ArgumentsJson = broker.OpenMethod, "", ""

		file, err := broker.ReadServerFile(a.serversPath())
		if err != nil {
			return out, connect.NewError(connect.CodeFailedPrecondition, err)
		}

		entry, ok := file.MCPServers[tool.GetServer()]
		if !ok {
			return out, connect.NewError(connect.CodeNotFound,
				fmt.Errorf("%q is not a published MCP server here", tool.GetServer()))
		}

		out.env = referencing(entry.Env)
		out.headers = referencing(entry.Headers)
	case tool.GetCommand() != "" && tool.GetServer() == "":
		file, err := broker.ReadCommandFile(a.commandsPath())
		if err != nil {
			return out, connect.NewError(connect.CodeFailedPrecondition, err)
		}

		// A command this machine does not publish has no configuration
		// to hand over; the broker never asks about one.
		out.env = referencing(file.Commands[tool.GetCommand()].Env)
	}

	tool.Secrets = secretVariables(out.env)
	tool.SecretHeaders = secretVariables(out.headers)

	// Which of them are strict is this machine's to say (decision BP).
	// They resolve against the configuration's own address, never an
	// environment's.
	tool.VaultAddr = a.configuredVaultAddr()

	var handed []string
	for _, v := range append(slices.Clone(tool.Secrets), tool.SecretHeaders...) {
		handed = append(handed, v.GetRefs()...)
	}

	tool.StrictRefs = a.StrictReferences(tool.GetVaultAddr(), handed)

	return out, nil
}

// referencing is the values that reference a secret. A plain value is the
// broker's own to use, and is not part of what an approval hands over.
func referencing(values map[string]string) map[string]string {
	out := map[string]string{}

	for name, value := range values {
		if len(resolve.References(value)) > 0 {
			out[name] = value
		}
	}

	return out
}

func secretVariables(values map[string]string) []*ladulasv1.SecretVariable {
	var out []*ladulasv1.SecretVariable

	for _, name := range slices.Sorted(maps.Keys(values)) {
		out = append(out, &ladulasv1.SecretVariable{
			Name: name,
			Refs: resolve.References(values[name]),
		})
	}

	return out
}

// resolveConfigured resolves an approved request's configured values with
// this machine's own credentials: the store's local:// secrets, the
// operator's Vault token, api://. A sealed store has no core, and resolves
// nothing.
func (a *App) resolveConfigured(
	ctx context.Context, values configuredValues,
) (env, headers []*ladulasv1.ResolvedVariable, err error) {
	current := a.currentCore()
	if current == nil {
		return nil, nil, connect.NewError(connect.CodeFailedPrecondition, a.noStoreError())
	}

	opts := []resolve.Option{
		resolve.WithConfigDir(a.Config.SecretsConfigDir()),
		resolve.WithSecrets(vaultSecrets{vault: current.vault}),
		resolve.WithCache(current.vaultCache),
		// ladulasd's own environment is not consulted for VAULT_ADDR:
		// the configuration's address is the one these resolve against.
		resolve.WithEnviron(func(string) string { return "" }),
	}

	seen := a.vaultSeen(current.vault)
	defer seen.record()

	opts = append(opts, resolve.WithVaultSeen(seen.see))

	resolveSet := func(values map[string]string) ([]*ladulasv1.ResolvedVariable, error) {
		if len(values) == 0 {
			return nil, nil
		}

		resolved, err := resolve.Values(ctx, values, opts...)
		if err != nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err)
		}

		var out []*ladulasv1.ResolvedVariable

		for _, name := range slices.Sorted(maps.Keys(resolved)) {
			out = append(out, &ladulasv1.ResolvedVariable{
				Name:  name,
				Value: resolved[name],
				Refs:  resolve.References(values[name]),
			})
		}

		return out, nil
	}

	if env, err = resolveSet(values.env); err != nil {
		return nil, nil, err
	}

	if headers, err = resolveSet(values.headers); err != nil {
		return nil, nil, err
	}

	return env, headers, nil
}
