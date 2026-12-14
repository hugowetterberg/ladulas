package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/resolve"
	"github.com/hugowetterberg/ladulas/pkg/identity"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Env-file resolution and the local:// secrets (decision BD): ttrun's job,
// done here because the secrets are the store's.

// resolveEnviron is what a resolution reads from the asking program's
// environment. Nothing else it sends is looked at.
var resolveEnviron = []string{"VAULT_ADDR", "TTRUN_PROFILE"}

// vaultSecrets is the store as a [resolve.Store]. A resolution never writes a
// secret: it is not given a prompt, so the Put is only there for the
// interface.
type vaultSecrets struct {
	vault *keystore.Vault
}

func (v vaultSecrets) Get(name string) (string, error) {
	value, err := v.vault.Secret(name)
	if errors.Is(err, keystore.ErrSecretNotFound) {
		return "", resolve.ErrNotFound
	}

	return value, err
}

func (v vaultSecrets) Put(name, value string) error {
	return v.vault.PutSecret(name, value)
}

// ResolveEnv decides a secret-resolution request and, if it is approved,
// resolves the env file.
//
// The references are read after the decision and not before. docat resolved
// first so that its card could show what it had read; the reference set is
// known from the file without reading anything, and a refused resolution that
// has already fetched every Vault path has done the one thing the refusal was
// for.
func (s *controlService) ResolveEnv(
	ctx context.Context, req *connect.Request[ladulasv1.ResolveEnvRequest],
) (*connect.Response[ladulasv1.ResolveEnvResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	var (
		out *ladulasv1.ResolveEnvResponse
		err error
	)

	// A program on this machine names an agent machine on its own word.
	unprove(req.Msg.GetAgent())

	// Printing a secret is an operator's act (decision CB). An agent machine
	// has secrets resolved for what it runs; it is told so here rather than
	// by the holder, which would refuse it too.
	if req.Msg.GetReveal() && s.app.isAgentMachine() {
		return nil, connect.NewError(connect.CodePermissionDenied, errRevealOnAgent)
	}

	if s.app.resolvesOnHolder() {
		out, err = s.app.remoteResolve(ctx, req.Msg)
	} else {
		out, err = s.app.resolveEnv(ctx, req.Msg, localapi.PeerFrom(ctx))
	}

	if err != nil {
		return nil, err
	}

	return connect.NewResponse(out), nil
}

// resolveEnv is the resolution itself, for a program on this machine or, with
// the agent named on the request, for an agent machine over the peer channel.
func (a *App) resolveEnv(
	ctx context.Context, req *ladulasv1.ResolveEnvRequest, process *ladulasv1.ClientProcess,
) (*ladulasv1.ResolveEnvResponse, error) {
	current := a.currentCore()
	if current == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, a.noStoreError())
	}

	vault := current.vault
	environ := req.GetEnviron()

	var warnings bytes.Buffer

	seen := a.vaultSeen(vault)
	defer seen.record()

	env, err := resolve.Load(req.GetEnvFile(), req.GetProfile(),
		resolve.WithVaultSeen(seen.see),
		resolve.WithConfigDir(a.Config.SecretsConfigDir()),
		resolve.WithSecrets(vaultSecrets{vault: vault}),
		resolve.WithCache(current.vaultCache),
		resolve.WithWarnings(&warnings),
		resolve.WithEnviron(func(name string) string {
			if !slices.Contains(resolveEnviron, name) {
				return ""
			}

			return environ[name]
		}))
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("read the env file: %w", err))
	}

	op := &ladulasv1.SecretResolutionRequest{
		Agent:   req.GetAgent(),
		EnvFile: req.GetEnvFilePath(),
		Reveal:  req.GetReveal(),
		Command: req.GetCommand(),
		Argv:    req.GetArgv(),
		Cwd:     req.GetCwd(),
	}

	for _, entry := range env.Entries {
		refs := resolve.References(entry.Value)

		op.Variables = append(op.Variables, &ladulasv1.SecretVariable{
			Name: entry.Key,
			Refs: refs,
		})

		for _, ref := range refs {
			if !slices.Contains(op.Refs, ref) {
				op.Refs = append(op.Refs, ref)
			}
		}
	}

	// This machine's own word on which of them are strict, for the card
	// (decision BP).
	op.VaultAddr = keystore.NormalizeVaultAddr(env.VaultAddr())
	op.StrictRefs = a.StrictReferences(op.GetVaultAddr(), op.Refs)

	msg := &ladulasv1.ApprovalRequest{
		RequestId: identity.NewRequestID(),
		CreatedAt: timestamppb.Now(),
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION,
		Operation: &ladulasv1.ApprovalRequest_SecretResolution{SecretResolution: op},
	}

	if err := setDecisionTimeout(msg, req.GetTimeout()); err != nil {
		return nil, err
	}

	requester := a.requesterInfo()
	requester.Local = true
	requester.Process = process
	msg.Requester = requester

	resp, _, err := current.engine.SubmitSigned(ctx, msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("approval: %w", err))
	}

	out := &ladulasv1.ResolveEnvResponse{
		Decision:  resp.GetDecision(),
		Source:    resp.GetSource(),
		Reason:    resp.GetReason(),
		Approver:  resp.GetApprover(),
		RequestId: msg.GetRequestId(),
		Profile:   env.Profile,
	}

	if text := strings.TrimSpace(warnings.String()); text != "" {
		out.Warnings = strings.Split(text, "\n")
	}

	if resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		return out, nil
	}

	// The references are read with this machine's own credentials — the
	// store's local:// secrets, the operator's Vault token, api:// — and the
	// values go to the requester, an agent machine included. Safe only
	// because the engine has just approved this resolution, with every
	// reference on the card; nothing is read before that (decision BD).
	entries, err := env.Resolve(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	for _, entry := range entries {
		out.Variables = append(out.Variables, &ladulasv1.ResolvedVariable{
			Name:  entry.Name,
			Value: entry.Value,
			Refs:  entry.Refs,
		})
	}

	return out, nil
}

// setDecisionTimeout puts the caller's timeout on a request, bounded the way
// RequestDecision bounds it. Zero leaves the signing budget.
func setDecisionTimeout(msg *ladulasv1.ApprovalRequest, timeout *durationpb.Duration) error {
	if timeout == nil {
		return nil
	}

	d := timeout.AsDuration()
	if d < 0 || d > maxDecisionTimeout {
		return connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("a timeout is between zero and %s", maxDecisionTimeout))
	}

	if d > 0 {
		msg.Timeout = durationpb.New(d)
	}

	return nil
}

// ListSecrets lists the local:// secrets by name.
func (s *controlService) ListSecrets(
	_ context.Context, req *connect.Request[ladulasv1.ListSecretsRequest],
) (*connect.Response[ladulasv1.ListSecretsResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(&ladulasv1.ListSecretsResponse{
		Names: vault.SecretNames(req.Msg.GetPrefix()),
	}), nil
}

// SetSecret stores a local:// secret.
func (s *controlService) SetSecret(
	_ context.Context, req *connect.Request[ladulasv1.SetSecretRequest],
) (*connect.Response[ladulasv1.SetSecretResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	name := req.Msg.GetName()
	if err := validSecretName(name); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	if err := vault.PutSecret(name, req.Msg.GetValue()); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	s.app.lifecycle("secret " + name + " stored")

	return connect.NewResponse(&ladulasv1.SetSecretResponse{}), nil
}

// DeleteSecret removes a local:// secret.
func (s *controlService) DeleteSecret(
	_ context.Context, req *connect.Request[ladulasv1.DeleteSecretRequest],
) (*connect.Response[ladulasv1.DeleteSecretResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	name := req.Msg.GetName()

	err = vault.DeleteSecret(name)
	if errors.Is(err, keystore.ErrSecretNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	s.app.lifecycle("secret " + name + " deleted")

	return connect.NewResponse(&ladulasv1.DeleteSecretResponse{}), nil
}

// validSecretName refuses a name an env file could not refer to: a reference
// ends at the first "}}", and whitespace around one is not trimmed.
func validSecretName(name string) error {
	switch {
	case name == "":
		return errors.New("a secret has a name")
	case strings.Contains(name, "}}") || strings.Contains(name, "{{"):
		return errors.New("a secret's name cannot contain {{ or }}")
	case strings.TrimSpace(name) != name:
		return errors.New("a secret's name has no leading or trailing space")
	}

	return nil
}

// CredentialImports reports the first-unlock imports (decision BD).
func (s *controlService) CredentialImports(
	_ context.Context, _ *connect.Request[ladulasv1.CredentialImportsRequest],
) (*connect.Response[ladulasv1.CredentialImportsResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	out := &ladulasv1.CredentialImportsResponse{}

	for _, rec := range vault.CredentialImports() {
		out.Imports = append(out.Imports, &ladulasv1.CredentialImportRecord{
			Source:      rec.GetSource(),
			At:          rec.GetAt(),
			Imported:    rec.GetImported(),
			Left:        rec.GetLeft(),
			OldPairings: rec.GetOldPairings(),
		})
	}

	return connect.NewResponse(out), nil
}
