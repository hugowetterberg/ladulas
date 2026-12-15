package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/resolve"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The Tools pages' calls (decision BQ): the broker's mcp.json and
// commands.json read and written from a screen, and the resolver's own
// configuration.
//
// ladulasd writes the broker's files rather than the broker, although the
// broker is the one that reads them: the broker is the process that runs
// what somebody else asked for, and it has no business being able to change
// what it publishes. None of these writes is a decision. They hand nothing
// over — a reference written into an entry is resolved only for a run or a
// session that is itself decided — and they are what `ladulas commands
// publish` and an editor already do to the same files.

// configMu orders the writes to the broker's files and the resolver's
// configuration, so that two screens saving at once cannot interleave a
// read and a write.
var configMu sync.Mutex

// ToolsConfig reads the published servers and commands.
func (s *controlService) ToolsConfig(
	_ context.Context, _ *connect.Request[ladulasv1.ToolsConfigRequest],
) (*connect.Response[ladulasv1.ToolsConfigResponse], error) {
	return connect.NewResponse(s.toolsConfig()), nil
}

func (s *controlService) toolsConfig() *ladulasv1.ToolsConfigResponse {
	out := &ladulasv1.ToolsConfigResponse{
		ServersPath:  s.app.serversPath(),
		CommandsPath: s.app.commandsPath(),
	}

	servers, err := broker.ReadServerFile(out.GetServersPath())
	if err != nil {
		out.ServersError = err.Error()
	}

	vault := s.app.Vault()

	for _, name := range slices.Sorted(maps.Keys(servers.MCPServers)) {
		entry := servers.MCPServers[name]

		wire := &ladulasv1.MCPServerConfig{
			Name:     name,
			Type:     string(entry.Kind()),
			Command:  entry.Command,
			Args:     entry.Args,
			Env:      variablesToWire(entry.Env),
			Url:      entry.URL,
			Headers:  variablesToWire(entry.Headers),
			ReadOnly: entry.ReadOnly(),
		}

		_, wire.PlainAuthorization = entry.PlainAuthorization()

		if vault != nil && entry.Kind() == broker.ServerHTTP {
			_, wire.SignedIn = vault.BrokerToken(name)
		}

		out.Servers = append(out.Servers, wire)
	}

	commands, err := broker.ReadCommandFile(out.GetCommandsPath())
	if err != nil {
		out.CommandsError = err.Error()
	}

	for _, name := range slices.Sorted(maps.Keys(commands.Commands)) {
		cmd := commands.Commands[name]

		wire := &ladulasv1.CommandConfig{
			Name:           name,
			Description:    cmd.Description,
			CwdAllow:       cmd.CwdAllow,
			CwdDefault:     cmd.CwdDefault,
			MaxOutputBytes: int64(cmd.MaxOutputBytes),
			Env:            variablesToWire(cmd.Env),
		}

		if cmd.Timeout > 0 {
			wire.Timeout = durationpb.New(time.Duration(cmd.Timeout))
		}

		// What the broker would run, from the PATH ladulasd and its
		// children share.
		if path, err := exec.LookPath(name); err == nil {
			wire.Path = path
		}

		out.Commands = append(out.Commands, wire)
	}

	return out
}

func variablesToWire(vars map[string]string) []*ladulasv1.ConfigVariable {
	out := make([]*ladulasv1.ConfigVariable, 0, len(vars))

	for _, name := range slices.Sorted(maps.Keys(vars)) {
		out = append(out, &ladulasv1.ConfigVariable{
			Name:  name,
			Value: vars[name],
			Refs:  resolve.References(vars[name]),
		})
	}

	return out
}

func variablesFromWire(vars []*ladulasv1.ConfigVariable) (map[string]string, error) {
	if len(vars) == 0 {
		return nil, nil
	}

	out := make(map[string]string, len(vars))

	for _, v := range vars {
		if _, dup := out[v.GetName()]; dup {
			return nil, fmt.Errorf("%s is set twice", v.GetName())
		}

		out[v.GetName()] = v.GetValue()
	}

	return out, nil
}

// configError is a refused edit as a Connect error: the caller's mistake,
// or a file somebody has to fix by hand.
func configError(err error) error {
	switch {
	case errors.Is(err, broker.ErrConfigUnreadable):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, broker.ErrNotPublished):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, broker.ErrNameTaken):
		return connect.NewError(connect.CodeAlreadyExists, err)
	default:
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
}

// SaveMCPServer adds or replaces a published MCP server.
func (s *controlService) SaveMCPServer(
	_ context.Context, req *connect.Request[ladulasv1.SaveMCPServerRequest],
) (*connect.Response[ladulasv1.ToolsConfigResponse], error) {
	// The tools topic counts the servers and the commands (decision CE).
	defer s.app.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS)

	wire := req.Msg.GetServer()

	env, err := variablesFromWire(wire.GetEnv())
	if err != nil {
		return nil, configError(err)
	}

	headers, err := variablesFromWire(wire.GetHeaders())
	if err != nil {
		return nil, configError(err)
	}

	entry := broker.MCPServer{
		Type:    broker.ServerType(wire.GetType()),
		Command: wire.GetCommand(),
		Args:    wire.GetArgs(),
		Env:     env,
		URL:     wire.GetUrl(),
		Headers: headers,
	}

	if wire.GetReadOnly() {
		entry.Docat = &broker.ServerOptions{ReadOnly: true}
	}

	configMu.Lock()
	err = broker.PutServer(s.app.serversPath(), req.Msg.GetPreviousName(), wire.GetName(), entry)
	configMu.Unlock()

	if err != nil {
		return nil, configError(err)
	}

	s.app.lifecycle("MCP server " + wire.GetName() + " saved")

	return connect.NewResponse(s.toolsConfig()), nil
}

// DeleteMCPServer stops publishing an MCP server.
func (s *controlService) DeleteMCPServer(
	_ context.Context, req *connect.Request[ladulasv1.DeleteMCPServerRequest],
) (*connect.Response[ladulasv1.ToolsConfigResponse], error) {
	// The tools topic counts the servers and the commands (decision CE).
	defer s.app.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS)

	configMu.Lock()
	err := broker.DeleteServer(s.app.serversPath(), req.Msg.GetName())
	configMu.Unlock()

	if err != nil {
		return nil, configError(err)
	}

	s.app.lifecycle("MCP server " + req.Msg.GetName() + " removed")

	return connect.NewResponse(s.toolsConfig()), nil
}

// SavePublishedCommand publishes a command or replaces one.
func (s *controlService) SavePublishedCommand(
	_ context.Context, req *connect.Request[ladulasv1.SavePublishedCommandRequest],
) (*connect.Response[ladulasv1.ToolsConfigResponse], error) {
	// The tools topic counts the servers and the commands (decision CE).
	defer s.app.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS)

	wire := req.Msg.GetCommand()

	env, err := variablesFromWire(wire.GetEnv())
	if err != nil {
		return nil, configError(err)
	}

	cmd := broker.Command{
		Description:    wire.GetDescription(),
		CwdAllow:       wire.GetCwdAllow(),
		CwdDefault:     wire.GetCwdDefault(),
		MaxOutputBytes: int(wire.GetMaxOutputBytes()),
		Env:            env,
	}

	if wire.GetTimeout() != nil {
		cmd.Timeout = broker.Duration(wire.GetTimeout().AsDuration())
	}

	configMu.Lock()
	err = broker.PutCommand(s.app.commandsPath(), req.Msg.GetPreviousName(), wire.GetName(), cmd)
	configMu.Unlock()

	if err != nil {
		return nil, configError(err)
	}

	s.app.lifecycle("command " + wire.GetName() + " published")

	return connect.NewResponse(s.toolsConfig()), nil
}

// DeletePublishedCommand stops publishing a command.
func (s *controlService) DeletePublishedCommand(
	_ context.Context, req *connect.Request[ladulasv1.DeletePublishedCommandRequest],
) (*connect.Response[ladulasv1.ToolsConfigResponse], error) {
	// The tools topic counts the servers and the commands (decision CE).
	defer s.app.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS)

	configMu.Lock()
	err := broker.DeleteCommand(s.app.commandsPath(), req.Msg.GetName())
	configMu.Unlock()

	if err != nil {
		return nil, configError(err)
	}

	s.app.lifecycle("command " + req.Msg.GetName() + " unpublished")

	return connect.NewResponse(s.toolsConfig()), nil
}

// MoveHeaderToSecret stores a server's plain header as a local:// secret and
// writes the reference in its place. The value is read here and written to
// the store here, so it never crosses the socket.
func (s *controlService) MoveHeaderToSecret(
	_ context.Context, req *connect.Request[ladulasv1.MoveHeaderToSecretRequest],
) (*connect.Response[ladulasv1.ToolsConfigResponse], error) {
	// The tools topic counts the servers and the commands (decision CE).
	defer s.app.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_TOOLS)

	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	secret := req.Msg.GetSecret()
	if err := validSecretName(secret); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	configMu.Lock()
	defer configMu.Unlock()

	path := s.app.serversPath()

	file, err := broker.ReadServerFile(path)
	if err != nil {
		return nil, configError(fmt.Errorf("%w (%w)", broker.ErrConfigUnreadable, err))
	}

	server := req.Msg.GetServer()

	entry, ok := file.MCPServers[server]
	if !ok {
		return nil, configError(fmt.Errorf("%w: %s", broker.ErrNotPublished, server))
	}

	header := req.Msg.GetHeader()

	value, ok := entry.Headers[header]
	if !ok || value == "" {
		return nil, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("%s sends no %s header", server, header))
	}

	if len(resolve.References(value)) > 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("%s's %s header already references a secret", server, header))
	}

	if _, err := vault.Secret(secret); err == nil {
		return nil, connect.NewError(connect.CodeAlreadyExists,
			fmt.Errorf("a secret called %s exists already", secret))
	}

	if err := vault.PutSecret(secret, value); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	headers := maps.Clone(entry.Headers)
	headers[header] = "{{local://" + secret + "}}"
	entry.Headers = headers

	if err := broker.PutServer(path, server, server, entry); err != nil {
		// The secret stays stored: it is a copy of a value the file still
		// holds, and taking it out again could race a use of it.
		return nil, configError(err)
	}

	s.app.lifecycle("MCP server " + server + "'s " + header + " header moved to secret " + secret)

	return connect.NewResponse(s.toolsConfig()), nil
}

// SecretsConfig reads the resolver's configuration.
func (s *controlService) SecretsConfig(
	_ context.Context, _ *connect.Request[ladulasv1.SecretsConfigRequest],
) (*connect.Response[ladulasv1.SecretsConfigResponse], error) {
	return connect.NewResponse(s.secretsConfig()), nil
}

func (s *controlService) secretsConfig() *ladulasv1.SecretsConfigResponse {
	dir := s.app.Config.SecretsConfigDir()
	out := &ladulasv1.SecretsConfigResponse{Dir: dir}

	var problems []error

	cfg, err := resolve.LoadConfig(dir)
	if err != nil {
		problems = append(problems, err)
	}

	out.VaultAddr = cfg.DefaultVaultAddr
	out.Cache = cfg.Cache
	out.ApiEndpointTemplate = cfg.APIEndpointTemplate

	profiles, err := resolve.LoadProfiles(dir)
	if err != nil {
		problems = append(problems, err)
	}

	if len(problems) > 0 {
		out.Error = errors.Join(problems...).Error()
	}

	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		p := profiles[name]

		out.Profiles = append(out.Profiles, &ladulasv1.SecretsProfile{
			Name:                name,
			VaultAddr:           p.Config.VaultAddr,
			ApiEndpointTemplate: p.Config.APIEndpointTemplate,
			Variables:           slices.Sorted(maps.Keys(p.Variables)),
			ApiEndpoints:        slices.Sorted(maps.Keys(p.Config.APIEndpoints)),
			VariableValues:      variablesToWire(p.Variables),
			EndpointValues:      variablesToWire(p.Config.APIEndpoints),
		})
	}

	return out
}

// SetSecretsConfig writes the Vault address, the cache setting and the
// api:// template, keeping config.json's other settings.
func (s *controlService) SetSecretsConfig(
	_ context.Context, req *connect.Request[ladulasv1.SetSecretsConfigRequest],
) (*connect.Response[ladulasv1.SecretsConfigResponse], error) {
	dir := s.app.Config.SecretsConfigDir()

	configMu.Lock()
	defer configMu.Unlock()

	// A file that does not parse is refused rather than replaced, as the
	// broker's are.
	cfg, err := resolve.LoadConfig(dir)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	cfg.DefaultVaultAddr = req.Msg.GetVaultAddr()
	cfg.Cache = req.Msg.GetCache()
	cfg.APIEndpointTemplate = req.Msg.GetApiEndpointTemplate()

	if err := resolve.SaveConfig(dir, cfg); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	s.app.lifecycle("secrets configuration saved")

	return connect.NewResponse(s.secretsConfig()), nil
}

// profileError is a refused profile edit as a Connect error.
func profileError(err error) error {
	switch {
	case errors.Is(err, resolve.ErrProfilesUnreadable):
		return connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, resolve.ErrNoProfile):
		return connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, resolve.ErrProfileTaken):
		return connect.NewError(connect.CodeAlreadyExists, err)
	default:
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
}

// SaveSecretsProfile writes one profile's variables and api:// endpoints,
// keeping everything else profiles.yaml holds. What is written is the
// values as the file holds them — references, for a secret — and nothing
// is resolved: a profile is used by whatever resolves an env file naming
// it, which asks for its own decision.
func (s *controlService) SaveSecretsProfile(
	_ context.Context, req *connect.Request[ladulasv1.SaveSecretsProfileRequest],
) (*connect.Response[ladulasv1.SecretsConfigResponse], error) {
	vars, err := variablesFromWire(req.Msg.GetVariables())
	if err != nil {
		return nil, profileError(err)
	}

	endpoints, err := variablesFromWire(req.Msg.GetApiEndpoints())
	if err != nil {
		return nil, profileError(err)
	}

	configMu.Lock()
	err = resolve.PutProfile(s.app.Config.SecretsConfigDir(), req.Msg.GetPreviousName(), req.Msg.GetName(),
		resolve.ProfileEdit{Variables: vars, APIEndpoints: endpoints})
	configMu.Unlock()

	if err != nil {
		return nil, profileError(err)
	}

	s.app.lifecycle("secrets profile " + req.Msg.GetName() + " saved")

	return connect.NewResponse(s.secretsConfig()), nil
}

// DeleteSecretsProfile removes a profile.
func (s *controlService) DeleteSecretsProfile(
	_ context.Context, req *connect.Request[ladulasv1.DeleteSecretsProfileRequest],
) (*connect.Response[ladulasv1.SecretsConfigResponse], error) {
	configMu.Lock()
	err := resolve.DeleteProfile(s.app.Config.SecretsConfigDir(), req.Msg.GetName())
	configMu.Unlock()

	if err != nil {
		return nil, profileError(err)
	}

	s.app.lifecycle("secrets profile " + req.Msg.GetName() + " removed")

	return connect.NewResponse(s.secretsConfig()), nil
}
