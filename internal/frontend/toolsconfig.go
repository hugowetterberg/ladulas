package frontend

import (
	"context"
	"fmt"
	"math"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The Tools pages (decision BQ): the published MCP servers and commands, the
// local:// secrets by name, and the resolver's configuration. Like the tool
// rules, these go straight to the control socket and never through the
// bridge, which a phone serves: a phone does not edit what this machine
// publishes, and it never sees a secret's name list either.

// ConfigVar is an environment variable or header of a published server or
// command: a plain value, or one built from secret references.
type ConfigVar struct {
	Name  string
	Value string
	// Refs is the references in Value, as the daemon read them.
	Refs []string
}

// MCPServer is one entry of mcp.json.
type MCPServer struct {
	Name string
	// Type is "stdio" or "http".
	Type     string
	Command  string
	Args     []string
	Env      []ConfigVar
	URL      string
	Headers  []ConfigVar
	ReadOnly bool

	// SignedIn says an OAuth token is kept for a remote server, and
	// PlainAuthorization that its Authorization header is written in the
	// file as it is sent. Neither is saved.
	SignedIn           bool
	PlainAuthorization bool
}

// Remote reports a Streamable HTTP server.
func (s MCPServer) Remote() bool {
	return s.Type == "http"
}

// PublishedCommand is one entry of commands.json.
type PublishedCommand struct {
	Name           string
	Description    string
	CwdAllow       []string
	CwdDefault     string
	Timeout        time.Duration
	MaxOutputBytes int
	Env            []ConfigVar
	// Path is where the command is found on the daemon's PATH. Not saved.
	Path string
}

// ToolsConfig is what the broker publishes, as its files hold it.
type ToolsConfig struct {
	Servers      []MCPServer
	Commands     []PublishedCommand
	ServersPath  string
	CommandsPath string
	// ServersError and CommandsError say why a file could not be read.
	ServersError  string
	CommandsError string
}

// SecretsConfig is the resolver's configuration.
type SecretsConfig struct {
	VaultAddr   string
	Cache       bool
	APITemplate string
	Profiles    []SecretsProfile
	Dir         string
	Error       string
}

// SecretsProfile is one profile, summarised.
type SecretsProfile struct {
	Name         string
	VaultAddr    string
	APITemplate  string
	Variables    []string
	APIEndpoints []string
	// Vars and Endpoints are the same with their values, as the file
	// holds them: references, for a secret. What a save writes.
	Vars      []ConfigVar
	Endpoints []ConfigVar
}

// ToolsConfig reads the published servers and commands.
func (f *Frontend) ToolsConfig() (ToolsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.ToolsConfig(ctx, connect.NewRequest(&ladulasv1.ToolsConfigRequest{}))
	if err != nil {
		return ToolsConfig{}, fmt.Errorf("read what this machine publishes: %w", err)
	}

	return toolsConfigOf(resp.Msg), nil
}

// SaveMCPServer saves a server: a new one with previous empty, or the one
// called previous, renamed if its name changed.
func (f *Frontend) SaveMCPServer(previous string, server MCPServer) (ToolsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SaveMCPServer(ctx, connect.NewRequest(&ladulasv1.SaveMCPServerRequest{
		Server: &ladulasv1.MCPServerConfig{
			Name:     server.Name,
			Type:     server.Type,
			Command:  server.Command,
			Args:     server.Args,
			Env:      varsToWire(server.Env),
			Url:      server.URL,
			Headers:  varsToWire(server.Headers),
			ReadOnly: server.ReadOnly,
		},
		PreviousName: previous,
	}))
	if err != nil {
		return ToolsConfig{}, fmt.Errorf("save the server: %w", err)
	}

	return toolsConfigOf(resp.Msg), nil
}

// DeleteMCPServer stops publishing a server.
func (f *Frontend) DeleteMCPServer(name string) (ToolsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.DeleteMCPServer(ctx, connect.NewRequest(&ladulasv1.DeleteMCPServerRequest{Name: name}))
	if err != nil {
		return ToolsConfig{}, fmt.Errorf("remove the server: %w", err)
	}

	return toolsConfigOf(resp.Msg), nil
}

// SaveCommand publishes a command, as SaveMCPServer saves a server.
func (f *Frontend) SaveCommand(previous string, cmd PublishedCommand) (ToolsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	wire := &ladulasv1.CommandConfig{
		Name:           cmd.Name,
		Description:    cmd.Description,
		CwdAllow:       cmd.CwdAllow,
		CwdDefault:     cmd.CwdDefault,
		MaxOutputBytes: int64(cmd.MaxOutputBytes),
		Env:            varsToWire(cmd.Env),
	}

	if cmd.Timeout > 0 {
		wire.Timeout = durationpb.New(cmd.Timeout)
	}

	resp, err := f.client.SavePublishedCommand(ctx, connect.NewRequest(
		&ladulasv1.SavePublishedCommandRequest{Command: wire, PreviousName: previous}))
	if err != nil {
		return ToolsConfig{}, fmt.Errorf("save the command: %w", err)
	}

	return toolsConfigOf(resp.Msg), nil
}

// DeleteCommand stops publishing a command.
func (f *Frontend) DeleteCommand(name string) (ToolsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.DeletePublishedCommand(ctx, connect.NewRequest(
		&ladulasv1.DeletePublishedCommandRequest{Name: name}))
	if err != nil {
		return ToolsConfig{}, fmt.Errorf("stop publishing the command: %w", err)
	}

	return toolsConfigOf(resp.Msg), nil
}

// MoveHeaderToSecret stores a server's plain header as the secret named and
// puts the reference in its place. The value stays in the daemon.
func (f *Frontend) MoveHeaderToSecret(server, header, secret string) (ToolsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.MoveHeaderToSecret(ctx, connect.NewRequest(&ladulasv1.MoveHeaderToSecretRequest{
		Server: server, Header: header, Secret: secret,
	}))
	if err != nil {
		return ToolsConfig{}, fmt.Errorf("move the header to the secrets: %w", err)
	}

	return toolsConfigOf(resp.Msg), nil
}

// SecretNames lists the local:// secrets by name. Never a value.
func (f *Frontend) SecretNames() ([]string, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.ListSecrets(ctx, connect.NewRequest(&ladulasv1.ListSecretsRequest{}))
	if err != nil {
		return nil, fmt.Errorf("list the secrets: %w", err)
	}

	return resp.Msg.GetNames(), nil
}

// SetSecret stores a local:// secret, adding it or replacing its value.
func (f *Frontend) SetSecret(name, value string) error {
	ctx, cancel := call()
	defer cancel()

	_, err := f.client.SetSecret(ctx, connect.NewRequest(&ladulasv1.SetSecretRequest{Name: name, Value: value}))
	if err != nil {
		return fmt.Errorf("store the secret: %w", err)
	}

	return nil
}

// DeleteSecret removes a local:// secret.
func (f *Frontend) DeleteSecret(name string) error {
	ctx, cancel := call()
	defer cancel()

	_, err := f.client.DeleteSecret(ctx, connect.NewRequest(&ladulasv1.DeleteSecretRequest{Name: name}))
	if err != nil {
		return fmt.Errorf("delete the secret: %w", err)
	}

	return nil
}

// SecretsConfig reads the resolver's configuration.
func (f *Frontend) SecretsConfig() (SecretsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SecretsConfig(ctx, connect.NewRequest(&ladulasv1.SecretsConfigRequest{}))
	if err != nil {
		return SecretsConfig{}, fmt.Errorf("read the secrets configuration: %w", err)
	}

	return secretsConfigOf(resp.Msg), nil
}

// SetSecretsConfig writes the Vault address, the cache setting and the
// api:// endpoint template.
func (f *Frontend) SetSecretsConfig(vaultAddr string, cache bool, apiTemplate string) (SecretsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SetSecretsConfig(ctx, connect.NewRequest(&ladulasv1.SetSecretsConfigRequest{
		VaultAddr: vaultAddr, Cache: cache, ApiEndpointTemplate: apiTemplate,
	}))
	if err != nil {
		return SecretsConfig{}, fmt.Errorf("save the secrets configuration: %w", err)
	}

	return secretsConfigOf(resp.Msg), nil
}

// SaveSecretsProfile writes a profile's variables and api:// endpoints: a
// new one with previous empty, or the one called previous, renamed if its
// name changed. The rest of the file is kept.
func (f *Frontend) SaveSecretsProfile(previous string, p SecretsProfile) (SecretsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SaveSecretsProfile(ctx, connect.NewRequest(&ladulasv1.SaveSecretsProfileRequest{
		PreviousName: previous,
		Name:         p.Name,
		Variables:    varsToWire(p.Vars),
		ApiEndpoints: varsToWire(p.Endpoints),
	}))
	if err != nil {
		return SecretsConfig{}, fmt.Errorf("save the profile: %w", err)
	}

	return secretsConfigOf(resp.Msg), nil
}

// DeleteSecretsProfile removes a profile.
func (f *Frontend) DeleteSecretsProfile(name string) (SecretsConfig, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.DeleteSecretsProfile(ctx, connect.NewRequest(
		&ladulasv1.DeleteSecretsProfileRequest{Name: name}))
	if err != nil {
		return SecretsConfig{}, fmt.Errorf("remove the profile: %w", err)
	}

	return secretsConfigOf(resp.Msg), nil
}

// VaultHealth is what the configured Vault address's sys/health said.
type VaultHealth struct {
	Address string
	// State is one of the VaultNotSet… words.
	State  string
	Detail string
}

// The states of a VaultHealth.
const (
	VaultNotSet      = "not set"
	VaultReachable   = "reachable"
	VaultSealed      = "sealed"
	VaultUnreachable = "unreachable"
)

// VaultHealth asks the daemon to check the configured Vault address. The
// daemon makes the call, unauthenticated, with a short timeout.
func (f *Frontend) VaultHealth() (VaultHealth, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.VaultHealth(ctx, connect.NewRequest(&ladulasv1.VaultHealthRequest{}))
	if err != nil {
		return VaultHealth{}, fmt.Errorf("check Vault: %w", err)
	}

	out := VaultHealth{Address: resp.Msg.GetAddress(), Detail: resp.Msg.GetDetail()}

	switch resp.Msg.GetState() {
	case ladulasv1.VaultHealthResponse_STATE_NOT_SET:
		out.State = VaultNotSet
	case ladulasv1.VaultHealthResponse_STATE_REACHABLE:
		out.State = VaultReachable
	case ladulasv1.VaultHealthResponse_STATE_SEALED:
		out.State = VaultSealed
	default:
		out.State = VaultUnreachable
	}

	return out, nil
}

// RunningSession is one session of a published MCP server running now.
type RunningSession struct {
	Server  string
	Session string
	// Machine is the agent machine it is for, empty for a client here.
	Machine string
	// Client is the MCP client's own name, when it said.
	Client  string
	Started time.Time
}

// ToolsStatus is what the Tools pages draw beside the configuration.
type ToolsStatus struct {
	// Sessions are the running sessions by server. SessionsError says why
	// the broker could not say, and then they are unknown, not none.
	Sessions      map[string][]RunningSession
	SessionsError string
	// HandedOut is when each reference (local://name) was last handed out.
	// HandedOutError says why the audit log could not be read.
	HandedOut      map[string]time.Time
	HandedOutError string
}

// ToolsStatus reads the running sessions and the last hand-outs, which the
// daemon computes.
func (f *Frontend) ToolsStatus() (ToolsStatus, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.ToolsStatus(ctx, connect.NewRequest(&ladulasv1.ToolsStatusRequest{}))
	if err != nil {
		return ToolsStatus{}, fmt.Errorf("read what is running: %w", err)
	}

	out := ToolsStatus{
		Sessions:       map[string][]RunningSession{},
		SessionsError:  resp.Msg.GetSessionsError(),
		HandedOut:      map[string]time.Time{},
		HandedOutError: resp.Msg.GetHandedOutError(),
	}

	for _, s := range resp.Msg.GetSessions() {
		out.Sessions[s.GetServer()] = append(out.Sessions[s.GetServer()], RunningSession{
			Server:  s.GetServer(),
			Session: s.GetSession(),
			Machine: s.GetMachine(),
			Client:  s.GetClient(),
			Started: s.GetStarted().AsTime(),
		})
	}

	for _, h := range resp.Msg.GetHandedOut() {
		out.HandedOut[h.GetRef()] = h.GetAt().AsTime()
	}

	return out, nil
}

func toolsConfigOf(msg *ladulasv1.ToolsConfigResponse) ToolsConfig {
	out := ToolsConfig{
		ServersPath:   msg.GetServersPath(),
		CommandsPath:  msg.GetCommandsPath(),
		ServersError:  msg.GetServersError(),
		CommandsError: msg.GetCommandsError(),
	}

	for _, s := range msg.GetServers() {
		out.Servers = append(out.Servers, MCPServer{
			Name:               s.GetName(),
			Type:               s.GetType(),
			Command:            s.GetCommand(),
			Args:               s.GetArgs(),
			Env:                varsOf(s.GetEnv()),
			URL:                s.GetUrl(),
			Headers:            varsOf(s.GetHeaders()),
			ReadOnly:           s.GetReadOnly(),
			SignedIn:           s.GetSignedIn(),
			PlainAuthorization: s.GetPlainAuthorization(),
		})
	}

	for _, c := range msg.GetCommands() {
		cmd := PublishedCommand{
			Name:           c.GetName(),
			Description:    c.GetDescription(),
			CwdAllow:       c.GetCwdAllow(),
			CwdDefault:     c.GetCwdDefault(),
			MaxOutputBytes: int(min(c.GetMaxOutputBytes(), math.MaxInt32)),
			Env:            varsOf(c.GetEnv()),
			Path:           c.GetPath(),
		}

		if c.GetTimeout() != nil {
			cmd.Timeout = c.GetTimeout().AsDuration()
		}

		out.Commands = append(out.Commands, cmd)
	}

	return out
}

func secretsConfigOf(msg *ladulasv1.SecretsConfigResponse) SecretsConfig {
	out := SecretsConfig{
		VaultAddr:   msg.GetVaultAddr(),
		Cache:       msg.GetCache(),
		APITemplate: msg.GetApiEndpointTemplate(),
		Dir:         msg.GetDir(),
		Error:       msg.GetError(),
	}

	for _, p := range msg.GetProfiles() {
		out.Profiles = append(out.Profiles, SecretsProfile{
			Name:         p.GetName(),
			VaultAddr:    p.GetVaultAddr(),
			APITemplate:  p.GetApiEndpointTemplate(),
			Variables:    p.GetVariables(),
			APIEndpoints: p.GetApiEndpoints(),
			Vars:         varsOf(p.GetVariableValues()),
			Endpoints:    varsOf(p.GetEndpointValues()),
		})
	}

	return out
}

func varsOf(wire []*ladulasv1.ConfigVariable) []ConfigVar {
	out := make([]ConfigVar, 0, len(wire))

	for _, v := range wire {
		out = append(out, ConfigVar{Name: v.GetName(), Value: v.GetValue(), Refs: v.GetRefs()})
	}

	return out
}

func varsToWire(vars []ConfigVar) []*ladulasv1.ConfigVariable {
	out := make([]*ladulasv1.ConfigVariable, 0, len(vars))

	for _, v := range vars {
		out = append(out, &ladulasv1.ConfigVariable{Name: v.Name, Value: v.Value})
	}

	return out
}

// StrictMarks are the strict marks on the local:// secrets (decision BP):
// folders, each ending in "/", and single names.
type StrictMarks = keystore.StrictMarks

// strictLiftTimeout bounds the wait for a person to answer a lift: the
// signing budget, which is what the daemon waits when it is given none.
const strictLiftTimeout = approval.DefaultSignTimeout

// StrictMarks reads the strict marks.
func (f *Frontend) StrictMarks() (StrictMarks, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.StrictSecrets(ctx, connect.NewRequest(&ladulasv1.StrictSecretsRequest{}))
	if err != nil {
		return StrictMarks{}, fmt.Errorf("read the strict marks: %w", err)
	}

	return marksOf(resp.Msg), nil
}

func marksOf(m *ladulasv1.StrictSecretsResponse) StrictMarks {
	marks := StrictMarks{Folders: m.GetFolders(), Names: m.GetNames()}

	for _, v := range m.GetVault() {
		marks.Vault = append(marks.Vault, keystore.VaultMark{Addr: v.GetVaultAddr(), Path: v.GetPath()})
	}

	return marks
}

// SetStrict marks a secret or a folder ("prod/") strict, which takes effect
// at once, or asks for the mark to be lifted, which waits for a person to
// decide. lifted is false when the lift was not approved.
func (f *Frontend) SetStrict(target string, strict bool) (marks StrictMarks, lifted bool, err error) {
	return f.setStrict(&ladulasv1.SetSecretStrictRequest{Target: target, Strict: strict})
}

// SetVaultStrict is SetStrict for a Vault path or folder ("secret/prod/")
// at a Vault address (decision BP, step 5).
func (f *Frontend) SetVaultStrict(addr, path string, strict bool) (marks StrictMarks, lifted bool, err error) {
	return f.setStrict(&ladulasv1.SetSecretStrictRequest{
		Target: keystore.VaultScheme + path, VaultAddr: addr, Strict: strict,
	})
}

func (f *Frontend) setStrict(req *ladulasv1.SetSecretStrictRequest) (StrictMarks, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), strictLiftTimeout+time.Minute)
	defer cancel()

	resp, err := f.client.SetSecretStrict(ctx, connect.NewRequest(req))
	if err != nil {
		return StrictMarks{}, false, fmt.Errorf("change the strict mark: %w", err)
	}

	return marksOf(resp.Msg.GetMarks()), resp.Msg.GetDecision() == ladulasv1.Decision_DECISION_APPROVE, nil
}

// SeenVaultPath is a Vault path a resolution on the instance has read.
type SeenVaultPath = keystore.SeenVaultPath

// SeenVaultPaths reads the Vault paths resolutions have read: what the
// Secrets page offers to mark, since nothing may list Vault.
func (f *Frontend) SeenVaultPaths() ([]SeenVaultPath, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SeenVaultPaths(ctx, connect.NewRequest(&ladulasv1.SeenVaultPathsRequest{}))
	if err != nil {
		return nil, fmt.Errorf("read the Vault paths: %w", err)
	}

	out := make([]SeenVaultPath, 0, len(resp.Msg.GetPaths()))

	for _, p := range resp.Msg.GetPaths() {
		out = append(out, SeenVaultPath{Addr: p.GetVaultAddr(), Path: p.GetPath(), LastSeen: p.GetLastSeen().AsTime()})
	}

	return out, nil
}

// ForgetSeenVaultPaths drops seen paths at addr: a path, a folder's
// ("secret/prod/"), or, for an empty path, everything seen there. The strict
// marks are not touched. It reports how many went.
func (f *Frontend) ForgetSeenVaultPaths(addr, path string) (int, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.ForgetSeenVaultPaths(ctx, connect.NewRequest(&ladulasv1.ForgetSeenVaultPathsRequest{
		VaultAddr: addr, Path: path,
	}))
	if err != nil {
		return 0, fmt.Errorf("forget the Vault paths: %w", err)
	}

	return int(resp.Msg.GetForgotten()), nil
}
