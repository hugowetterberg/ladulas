package rulesync

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// Protecting a rule from an agent machine (decision BM).
//
// On an agent machine the CLI is the agent, and a rule it made a person's
// would reach the trusted machines as the agent's anyway, since they believe
// "person" only from a trusted machine. So the agent machine asks a trusted
// one: that machine's sync process asks a person through its own ladulasd,
// the way a git hold does (decision BJ), and on a yes writes the rule as a
// person's, which replicates back to everybody.

// ErrProtectDeclined is a protection a person said no to, or that nobody
// answered.
var ErrProtectDeclined = errors.New("the rule was not protected")

// ErrNoTrustedMachine is a protection asked for with no trusted machine to
// ask.
var ErrNoTrustedMachine = errors.New(
	"no trusted machine could be asked to protect the rule; " +
		"protect it in the Ladulås app on a trusted machine")

// ProtectDecider asks the approval engine whether to protect a rule. It is
// ladulasd's sync route in the daemon (peering.LadulasdRoute), and a fake in
// tests.
type ProtectDecider interface {
	DecideRuleProtect(
		ctx context.Context, req *ladulasv1.RuleProtectRequest,
	) (*ladulasv1.DecideRuleProtectResponse, error)
}

// Protect implements the peer API's RuleSyncService: a machine asks this
// one to make a rule a person's.
func (e *Engine) Protect(
	ctx context.Context, req *peerv1.ProtectRequest,
) (*peerv1.ProtectResponse, error) {
	caller, ok := peering.CallerFromContext(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no caller identity"))
	}

	if !e.rules.MachineTrusted() {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			errors.New("this machine is not a trusted one: its word that a rule is a person's would not count"))
	}

	if e.opts.Protect == nil {
		return nil, connect.NewError(connect.CodeUnavailable,
			errors.New("there is no approval engine to ask on this machine"))
	}

	sent := req.GetRule()
	if sent.GetId() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("name the rule"))
	}

	// The caller's row first, as the caller's: a rule that has not reached
	// this machine yet can be asked about, and nothing the caller says about
	// its owner counts for more than it would on the stream.
	_, err := e.rules.Merge(ctx, caller.ID, caller.Trusted, []rules.Row{rowFromProto(sent)})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	row, found, err := e.rules.Row(ctx, sent.GetId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if !found || row.Deleted {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("%w: %s", rules.ErrNotFound, sent.GetId()))
	}

	if row.Owner == rules.OwnerPerson {
		return &peerv1.ProtectResponse{Protected: true, Rule: rowToProto(row)}, nil
	}

	// The card shows this machine's copy of the rule, not the caller's.
	resp, err := e.opts.Protect.DecideRuleProtect(ctx, &ladulasv1.RuleProtectRequest{
		MachineFingerprint: caller.ID,
		RuleId:             row.ID,
		Kind:               string(row.Kind),
		Tier:               string(row.Scope.Tier),
		Folder:             row.Scope.FolderID,
		Project:            row.Scope.Project,
		Pattern:            row.Pattern,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}

	if resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE {
		reason := resp.GetReason()
		if reason == "" {
			reason = "declined"
		}

		return &peerv1.ProtectResponse{Reason: reason, Rule: rowToProto(row)}, nil
	}

	// What the person approved is the rule as the card showed it. The
	// agent machine's stream, or another Protect call, can change the
	// row while the card waits, and protecting whatever it says by the
	// time the answer comes would protect a rule nobody was shown — an
	// agent's "!secrets/" in place of the "*.cache" on the card, made a
	// person's and so able to undo the person's "secrets/".
	shown := row

	_, err = e.rules.ProtectAsShown(ctx, rules.ActorApproval, row.ID, shown)
	if errors.Is(err, rules.ErrProtectChanged) {
		e.log.WarnContext(ctx, "an approved protection was not written: the rule changed while a person was asked",
			"peer", caller.ID, "rule", row.ID, "shown", shown.Pattern)

		return &peerv1.ProtectResponse{Reason: err.Error(), Rule: rowToProto(row)}, nil
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	row, _, err = e.rules.Row(ctx, row.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	e.log.InfoContext(ctx, "a person protected a rule an agent machine asked about",
		"peer", caller.ID, "rule", row.ID, "pattern", row.Pattern)

	return &peerv1.ProtectResponse{Protected: true, Rule: rowToProto(row)}, nil
}

// AskProtect asks a trusted machine to make a rule a person's, for an agent
// machine, whose own word would not count, and waits for a person's answer.
// The trusted machines are asked in turn until one answers; its row is
// merged here at once, so that the answer shows before the stream brings it.
func (e *Engine) AskProtect(ctx context.Context, id string) (rules.StoredRule, error) {
	row, found, err := e.rules.Row(ctx, id)
	if err != nil {
		return rules.StoredRule{}, fmt.Errorf("read the rule: %w", err)
	}

	if !found || row.Deleted {
		return rules.StoredRule{}, fmt.Errorf("%w: %s", rules.ErrNotFound, id)
	}

	peers, err := e.peers.Store().List(ctx)
	if err != nil {
		return rules.StoredRule{}, fmt.Errorf("list peers: %w", err)
	}

	var tried []error

	for _, p := range peers {
		if !p.Trusted || p.State() != peering.StatePaired {
			continue
		}

		client := peerv1connect.NewRuleSyncServiceClient(e.peers.StreamClient(p.ID),
			peering.BaseURL(peering.RouteAddress), connect.WithReadMaxBytes(peering.MaxMessageBytes))

		resp, err := client.Protect(ctx, &peerv1.ProtectRequest{Rule: rowToProto(row)})
		if err != nil {
			if ctx.Err() != nil {
				return rules.StoredRule{}, ctx.Err() //nolint:wrapcheck // the caller's own
			}

			tried = append(tried, fmt.Errorf("%s: %w", p.Name, err))

			continue
		}

		if !resp.GetProtected() {
			return rules.StoredRule{}, fmt.Errorf("%w: %s on %s", ErrProtectDeclined, resp.GetReason(), p.Name)
		}

		_, err = e.rules.Merge(ctx, p.ID, true, []rules.Row{rowFromProto(resp.GetRule())})
		if err != nil {
			return rules.StoredRule{}, fmt.Errorf("merge the protected rule: %w", err)
		}

		return e.rules.Get(ctx, id) //nolint:wrapcheck // the store's own
	}

	if len(tried) > 0 {
		return rules.StoredRule{}, fmt.Errorf("%w: %w", ErrNoTrustedMachine, errors.Join(tried...))
	}

	return rules.StoredRule{}, ErrNoTrustedMachine
}
