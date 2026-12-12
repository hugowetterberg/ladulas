package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// Strict marks from a card on another machine (decision BS).
//
// A card offers to mark strict what its request hands over (decision BP, step
// 5), and the marks live with the instance that resolves the references,
// which is the requester. A desktop card for its own instance's request marks
// there and then. An approver on another machine — a phone, above all — asks
// the requester, over the same road FetchDiff takes and under the same rule:
// only about a request this instance has out to that peer at that moment.
//
// What makes it safe to take an approver's word is how little of it there
// is. The approver names marks by the label its card showed; this instance
// works the offers out again from its own copy of the request, with its own
// Vault address, and marks only those. There is no way to say "lift": the call
// has no such field, and a lift stays a STRICT_LIFT request a person decides.
// And marking answers nothing — the request goes on waiting, now for a person
// whatever a rule says.

// StrictMarker sets a mark in this instance's store on a paired approver's
// word, once the node has checked the mark is one the approver's request
// offers. It only ever tightens; there is no way to lift through it.
type StrictMarker interface {
	MarkStrict(offer keystore.StrictOffer, by string) error
}

// maxStrictMarks bounds one call. A request offers two marks per reference it
// hands over, and nothing real hands over this many.
const maxStrictMarks = 64

// MakeStrict marks strict what an approver looking at a request asks to.
func (s *peerService) MakeStrict(
	ctx context.Context,
	req *connect.Request[ladulasv1.MakeStrictRequest],
) (*connect.Response[ladulasv1.MakeStrictResponse], error) {
	// approverFor is called first, so that an unpaired caller or one that
	// does not approve learns nothing — not even whether marking is possible.
	peer, record, err := s.node.approverFor(ctx)
	if err != nil {
		return nil, err
	}

	if s.node.strict == nil {
		return nil, connect.NewError(connect.CodeUnimplemented,
			errors.New("this instance keeps no strict marks"))
	}

	marks := req.Msg.GetMarks()
	if len(marks) == 0 || len(marks) > maxStrictMarks {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("name between 1 and %d marks", maxStrictMarks))
	}

	// Every request out to a remote approver started on this machine — the
	// engine never passes a peer's request on (approval.RemoteHandler) — so
	// its references are this instance's, and so are their marks.
	request := s.node.tracked(req.Msg.GetRequestId(), peer.Fingerprint)
	if request == nil {
		return nil, connect.NewError(connect.CodeNotFound,
			errors.New("this instance is not waiting on that request from you"))
	}

	offers, err := offered(request.msg, marks)
	if err != nil {
		return nil, err
	}

	by := record.GetName()
	if by == "" {
		by = peer.Fingerprint
	}

	out := &ladulasv1.MakeStrictResponse{}

	for _, offer := range offers {
		if err := s.node.strict.MarkStrict(offer, by); err != nil {
			if errors.Is(err, keystore.ErrSealedVault) {
				return nil, connect.NewError(connect.CodeFailedPrecondition, err)
			}

			return nil, connect.NewError(connect.CodeInternal,
				fmt.Errorf("mark %s: %w", offer.Label, err))
		}

		out.Marked = append(out.Marked, offer.Label)
	}

	s.node.log.Info("marked strict from an approver's card",
		"peer", by, "request_id", req.Msg.GetRequestId(), "marks", out.GetMarked())

	return connect.NewResponse(out), nil
}

// offered is the offers on msg that marks names, in the order named, or an
// error naming the first that is not on offer. Nothing is marked unless all
// of them are: a call that is partly refused is a card out of step with the
// request, and half-doing it would leave a person guessing which half.
func offered(
	msg *ladulasv1.ApprovalRequest, marks []string,
) ([]keystore.StrictOffer, error) {
	available := keystore.StrictOffers(approval.HandedRefs(msg))

	var out []keystore.StrictOffer

	for _, label := range marks {
		i := slices.IndexFunc(available, func(o keystore.StrictOffer) bool {
			return o.Label == label
		})
		if i < 0 {
			return nil, connect.NewError(connect.CodePermissionDenied,
				fmt.Errorf("%q is not something that request offers to mark strict", label))
		}

		if !slices.Contains(out, available[i]) {
			out = append(out, available[i])
		}
	}

	return out, nil
}

// MakeRemoteStrict asks a requester to mark strict what one of its requests
// hands over, by the labels its card offered (decision BS), and returns those
// it marked.
func (n *Node) MakeRemoteStrict(
	ctx context.Context, fingerprint, requestID string, marks []string,
) ([]string, error) {
	record, ok := n.trust.Peer(fingerprint)
	if !ok {
		return nil, fmt.Errorf("peer: %s is not a paired peer", fingerprint)
	}

	// A person is waiting at a card, so this is bounded the way a diff fetch
	// is: a requester that has gone away turns into a message.
	ctx, cancel := context.WithTimeout(ctx, diffFetchTimeout)
	defer cancel()

	var marked []string

	err := n.call(ctx, record, func(
		ctx context.Context, client *http.Client, baseURL string,
	) error {
		approvals := ladulasv1connect.NewApprovalServiceClient(client, baseURL)

		resp, err := approvals.MakeStrict(ctx, connect.NewRequest(
			&ladulasv1.MakeStrictRequest{RequestId: requestID, Marks: marks}))
		if err != nil {
			return err //nolint:wrapcheck // call wraps it with the address
		}

		marked = resp.Msg.GetMarked()

		return nil
	})
	if err != nil {
		return nil, err
	}

	return marked, nil
}
