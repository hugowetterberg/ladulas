package app

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/resolve"
	"github.com/hugowetterberg/ladulas/pkg/identity"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Strict secrets (decision BP): a local:// secret, or a folder of them, that a
// person decides every resolution of. An allow rule does not answer a request
// that names one; deny rules still do.

// StrictReferences is the references among refs that name a strict local://
// secret or a strict Vault path, or none while sealed. It is the one check
// for "does handing these over need a person whatever the rules say": the
// tool rules ask it of every secret resolution, and anything else that
// hands configured secrets over — opening an MCP session, running a command
// with secrets in its env — asks it before letting a rule answer.
//
// vaultAddr is the address the vault:// references among refs resolve
// against. A Vault mark is scoped to an address, but only an address this
// machine's configuration names is taken at its word: one that only the
// asking program's VAULT_ADDR names, or none, is matched against the marks
// at every address, since an alias of a marked server would otherwise step
// round its marks with the operator's own token.
func (a *App) StrictReferences(vaultAddr string, refs []string) []string {
	vault := a.Vault()
	if vault == nil {
		return nil
	}

	return vault.StrictMarks().StrictReferencesAt(a.knownVaultAddr(vaultAddr), refs)
}

// knownVaultAddr is addr, normalised, when the resolver's configuration
// names it, and empty when it does not.
func (a *App) knownVaultAddr(addr string) string {
	addr = keystore.NormalizeVaultAddr(addr)
	if addr == "" {
		return ""
	}

	configured, err := resolve.ConfiguredVaultAddrs(a.Config.SecretsConfigDir())
	if err != nil {
		return ""
	}

	for _, c := range configured {
		if keystore.NormalizeVaultAddr(c) == addr {
			return addr
		}
	}

	return ""
}

// configuredVaultAddr is the configuration's default Vault address, which
// a published tool's references and a Vault mark without one resolve
// against. Empty when there is none or it does not read.
func (a *App) configuredVaultAddr() string {
	cfg, err := resolve.LoadConfig(a.Config.SecretsConfigDir())
	if err != nil {
		return ""
	}

	return keystore.NormalizeVaultAddr(cfg.DefaultVaultAddr)
}

// vaultSeen gathers the Vault paths one resolution read, to be written to
// the store in one go when it is done (decision BP, step 5): what the
// Secrets page can offer to mark, since nothing here may list Vault.
type vaultSeen struct {
	app   *App
	vault *keystore.Vault
	mu    sync.Mutex
	paths map[string][]string
}

func (a *App) vaultSeen(vault *keystore.Vault) *vaultSeen {
	return &vaultSeen{app: a, vault: vault, paths: map[string][]string{}}
}

func (s *vaultSeen) see(addr, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !slices.Contains(s.paths[addr], path) {
		s.paths[addr] = append(s.paths[addr], path)
	}
}

// record writes what was seen, whether or not the whole resolution
// succeeded: each path in it did resolve.
func (s *vaultSeen) record() {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()

	for addr, paths := range s.paths {
		if err := s.vault.SeeVaultPaths(addr, paths, now); err != nil {
			s.app.log.Warn("could not record the Vault paths a resolution read",
				"vault_addr", addr, "error", err)
		}
	}
}

// SeenVaultPaths lists the Vault paths resolutions here have read.
func (s *controlService) SeenVaultPaths(
	_ context.Context, _ *connect.Request[ladulasv1.SeenVaultPathsRequest],
) (*connect.Response[ladulasv1.SeenVaultPathsResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(&ladulasv1.SeenVaultPathsResponse{Paths: seenToWire(vault)}), nil
}

func seenToWire(vault *keystore.Vault) []*ladulasv1.SeenVaultPath {
	var out []*ladulasv1.SeenVaultPath

	for _, p := range vault.SeenVaultPaths() {
		out = append(out, &ladulasv1.SeenVaultPath{
			VaultAddr: p.Addr, Path: p.Path, LastSeen: timestamppb.New(p.LastSeen),
		})
	}

	return out
}

// ForgetSeenVaultPaths drops seen paths at an address: a path, a folder's
// paths, or everything seen there. It is not a decision, because it loosens
// nothing: the marks are not touched, and a mark covers a path whether or
// not it has been seen. What it can narrow is a lift card's list of the seen
// paths the mark covers; the card still names the mark, which is what is
// being decided (§10).
func (s *controlService) ForgetSeenVaultPaths(
	_ context.Context, req *connect.Request[ladulasv1.ForgetSeenVaultPathsRequest],
) (*connect.Response[ladulasv1.ForgetSeenVaultPathsResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	addr, path := req.Msg.GetVaultAddr(), req.Msg.GetPath()
	if addr == "" {
		addr = s.app.configuredVaultAddr()
	}

	n, err := vault.ForgetVaultPaths(addr, path)

	switch {
	case errors.Is(err, keystore.ErrSealedVault):
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	case err != nil:
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	if n > 0 {
		what := "everything"
		if p := keystore.NormalizeVaultPath(path); p != "" {
			what = keystore.VaultScheme + p
		}

		s.app.lifecycle(fmt.Sprintf("forgot %d seen Vault path(s): %s at %s",
			n, what, keystore.NormalizeVaultAddr(addr)))
	}

	return connect.NewResponse(&ladulasv1.ForgetSeenVaultPathsResponse{
		Forgotten: int32(min(n, math.MaxInt32)),
		Paths:     seenToWire(vault),
	}), nil
}

// StrictSecrets lists the strict marks.
func (s *controlService) StrictSecrets(
	_ context.Context, _ *connect.Request[ladulasv1.StrictSecretsRequest],
) (*connect.Response[ladulasv1.StrictSecretsResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(marksToWire(vault.StrictMarks())), nil
}

func marksToWire(marks keystore.StrictMarks) *ladulasv1.StrictSecretsResponse {
	out := &ladulasv1.StrictSecretsResponse{Folders: marks.Folders, Names: marks.Names}

	for _, m := range marks.Vault {
		out.Vault = append(out.Vault, &ladulasv1.VaultPathMark{VaultAddr: m.Addr, Path: m.Path})
	}

	return out
}

// SetSecretStrict marks a secret or a folder strict, at once, or asks a
// person to lift a mark and waits for the answer.
//
// The asymmetry is the point. A mark only ever sends more to a person, so
// nobody needs to agree to it. Lifting one lets a rule hand the secrets over
// again, and if a process at this socket could do that by itself, a mark would
// stop nothing that can reach the socket — which is every process running as
// the user, the same ones that can write a rule.
func (s *controlService) SetSecretStrict(
	ctx context.Context, req *connect.Request[ladulasv1.SetSecretStrictRequest],
) (*connect.Response[ladulasv1.SetSecretStrictResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	target := req.Msg.GetTarget()

	if strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(target), "{{"), keystore.VaultScheme) {
		return s.setVaultPathStrict(ctx, vault, req.Msg)
	}

	if req.Msg.GetStrict() {
		if err := vault.MarkStrict(target); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}

		s.app.lifecycle("secrets marked strict: " + target)

		// Waiting requests that name it are a person's now too.
		s.app.toolRulesChanged()

		return connect.NewResponse(&ladulasv1.SetSecretStrictResponse{
			Decision: ladulasv1.Decision_DECISION_APPROVE,
			Marks:    marksToWire(vault.StrictMarks()),
		}), nil
	}

	marks := vault.StrictMarks()

	isFolder := keystore.IsFolderMark(target)
	if (isFolder && !slices.Contains(marks.Folders, target)) ||
		(!isFolder && !slices.Contains(marks.Names, target)) {
		return nil, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("%s is not marked strict", target))
	}

	lift := &ladulasv1.StrictLiftRequest{Target: target, Folder: isFolder}

	after := keystore.StrictMarks{
		Folders: slices.DeleteFunc(slices.Clone(marks.Folders), func(f string) bool { return f == target }),
		Names:   slices.DeleteFunc(slices.Clone(marks.Names), func(n string) bool { return n == target }),
	}

	for _, name := range vault.SecretNames("") {
		if !slices.Contains(marks.CoveredBy(name), target) {
			continue
		}

		lift.Covered = append(lift.Covered, name)

		for _, by := range after.CoveredBy(name) {
			if !slices.Contains(lift.StillCoveredBy, by) {
				lift.StillCoveredBy = append(lift.StillCoveredBy, by)
			}
		}
	}

	out, err := s.askLift(ctx, lift, req.Msg.GetTimeout())
	if err != nil {
		return nil, err
	}

	if out.GetDecision() == ladulasv1.Decision_DECISION_APPROVE {
		err := vault.UnmarkStrict(target)
		if err != nil && !errors.Is(err, keystore.ErrNotStrict) {
			return nil, connect.NewError(connect.CodeInternal, err)
		}

		s.app.lifecycle("strict lifted from " + target)
	}

	out.Marks = marksToWire(vault.StrictMarks())

	return connect.NewResponse(out), nil
}

// askLift puts a lift to a person and waits for the answer.
func (s *controlService) askLift(
	ctx context.Context, lift *ladulasv1.StrictLiftRequest, timeout *durationpb.Duration,
) (*ladulasv1.SetSecretStrictResponse, error) {
	msg := &ladulasv1.ApprovalRequest{
		RequestId: identity.NewRequestID(),
		CreatedAt: timestamppb.Now(),
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_STRICT_LIFT,
		Operation: &ladulasv1.ApprovalRequest_StrictLift{StrictLift: lift},
	}

	if err := setDecisionTimeout(msg, timeout); err != nil {
		return nil, err
	}

	requester := s.app.requesterInfo()
	requester.Local = true
	requester.Process = localapi.PeerFrom(ctx)
	msg.Requester = requester

	resp, _, err := s.app.Engine().SubmitSigned(ctx, msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("approval: %w", err))
	}

	return &ladulasv1.SetSecretStrictResponse{
		Decision:  resp.GetDecision(),
		Source:    resp.GetSource(),
		Reason:    resp.GetReason(),
		RequestId: msg.GetRequestId(),
	}, nil
}

// setVaultPathStrict is SetSecretStrict for a vault:// target (decision BP,
// step 5): the same asymmetry, a mark at once and a lift asked of a person,
// for a mark scoped to a Vault address.
func (s *controlService) setVaultPathStrict(
	ctx context.Context, vault *keystore.Vault, req *ladulasv1.SetSecretStrictRequest,
) (*connect.Response[ladulasv1.SetSecretStrictResponse], error) {
	addr := req.GetVaultAddr()
	if addr == "" {
		addr = s.app.configuredVaultAddr()
	}

	mark := keystore.VaultMark{
		Addr: keystore.NormalizeVaultAddr(addr),
		Path: keystore.NormalizeVaultPath(req.GetTarget()),
	}

	if req.GetStrict() {
		if err := vault.MarkVaultStrict(mark.Addr, mark.Path); err != nil {
			if errors.Is(err, keystore.ErrSealedVault) {
				return nil, connect.NewError(connect.CodeFailedPrecondition, err)
			}

			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}

		s.app.lifecycle("Vault path marked strict: " + mark.Ref() + " at " + mark.Addr)
		s.app.toolRulesChanged()

		return connect.NewResponse(&ladulasv1.SetSecretStrictResponse{
			Decision: ladulasv1.Decision_DECISION_APPROVE,
			Marks:    marksToWire(vault.StrictMarks()),
		}), nil
	}

	marks := vault.StrictMarks()
	if !slices.Contains(marks.Vault, mark) {
		return nil, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("%s is not marked strict at %s", mark.Ref(), mark.Addr))
	}

	lift := &ladulasv1.StrictLiftRequest{
		Target: mark.Path, Folder: mark.IsFolder(), VaultAddr: mark.Addr,
	}

	after := keystore.StrictMarks{Vault: slices.DeleteFunc(slices.Clone(marks.Vault),
		func(m keystore.VaultMark) bool { return m == mark })}

	for _, seen := range vault.SeenVaultPaths() {
		if !mark.Covers(seen.Addr, seen.Path) {
			continue
		}

		lift.Covered = append(lift.Covered, keystore.VaultScheme+seen.Path)

		for _, by := range after.VaultCoveredBy(seen.Addr, seen.Path) {
			if !slices.Contains(lift.StillCoveredBy, by.Ref()) {
				lift.StillCoveredBy = append(lift.StillCoveredBy, by.Ref())
			}
		}
	}

	out, err := s.askLift(ctx, lift, req.GetTimeout())
	if err != nil {
		return nil, err
	}

	if out.GetDecision() == ladulasv1.Decision_DECISION_APPROVE {
		err := vault.UnmarkVaultStrict(mark.Addr, mark.Path)
		if err != nil && !errors.Is(err, keystore.ErrNotStrict) {
			return nil, connect.NewError(connect.CodeInternal, err)
		}

		s.app.lifecycle("strict lifted from " + mark.Ref() + " at " + mark.Addr)
	}

	out.Marks = marksToWire(vault.StrictMarks())

	return connect.NewResponse(out), nil
}

// strictMarker sets the marks a paired approver asks for from its card
// (decision BS). The peer node has already checked that the mark is one the
// approver's request offers, worked out from this instance's own copy of it,
// with this instance's Vault address; what is left is the mark itself, which
// is SetSecretStrict's tightening half and nothing else. There is no lift
// here, and no way to reach one.
type strictMarker struct {
	app   *App
	vault *keystore.Vault
}

var _ peer.StrictMarker = strictMarker{}

func (m strictMarker) MarkStrict(offer keystore.StrictOffer, by string) error {
	if offer.Addr != "" {
		addr := keystore.NormalizeVaultAddr(offer.Addr)
		path := keystore.NormalizeVaultPath(offer.Target)

		if err := m.vault.MarkVaultStrict(addr, path); err != nil {
			return fmt.Errorf("mark %s at %s: %w", offer.Label, addr, err)
		}

		m.app.lifecycle("Vault path marked strict from a card on " + by + ": " +
			keystore.VaultScheme + path + " at " + addr)
	} else {
		if err := m.vault.MarkStrict(offer.Target); err != nil {
			return fmt.Errorf("mark %s: %w", offer.Label, err)
		}

		m.app.lifecycle("secrets marked strict from a card on " + by + ": " + offer.Target)
	}

	// Waiting requests that name it are a person's now too.
	m.app.toolRulesChanged()

	return nil
}
