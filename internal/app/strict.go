package app

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/identity"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Strict secrets (decision BP): a local:// secret, or a folder of them, that a
// person decides every resolution of. An allow rule does not answer a request
// that names one; deny rules still do.

// StrictReferences is the references among refs that name a strict local://
// secret, or none while sealed. It is the one check for "does handing these
// over need a person whatever the rules say": the tool rules ask it of every
// secret resolution, and anything else that hands configured secrets over —
// opening an MCP session, running a command with secrets in its env — asks it
// before letting a rule answer.
func (a *App) StrictReferences(refs []string) []string {
	vault := a.Vault()
	if vault == nil {
		return nil
	}

	return vault.StrictMarks().StrictReferences(refs)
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
	return &ladulasv1.StrictSecretsResponse{Folders: marks.Folders, Names: marks.Names}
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

	msg := &ladulasv1.ApprovalRequest{
		RequestId: identity.NewRequestID(),
		CreatedAt: timestamppb.Now(),
		Kind:      ladulasv1.RequestKind_REQUEST_KIND_STRICT_LIFT,
		Operation: &ladulasv1.ApprovalRequest_StrictLift{StrictLift: lift},
	}

	if err := setDecisionTimeout(msg, req.Msg.GetTimeout()); err != nil {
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

	out := &ladulasv1.SetSecretStrictResponse{
		Decision:  resp.GetDecision(),
		Source:    resp.GetSource(),
		Reason:    resp.GetReason(),
		RequestId: msg.GetRequestId(),
	}

	if resp.GetDecision() == ladulasv1.Decision_DECISION_APPROVE {
		err := vault.UnmarkStrict(target)
		if err != nil && !errors.Is(err, keystore.ErrNotStrict) {
			return nil, connect.NewError(connect.CodeInternal, err)
		}

		s.app.lifecycle("strict lifted from " + target)
	}

	out.Marks = marksToWire(vault.StrictMarks())

	return connect.NewResponse(out), nil
}
