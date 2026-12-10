package localapi

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// PeerService implements localv1connect.PeerServiceHandler on top of the
// daemon's peering service.
// The machines are Ladulås's paired ones (decision BI): this lists them as
// sync sees them, and refuses to pair or forget.
type PeerService struct {
	peers *peering.Service
}

var _ localv1connect.PeerServiceHandler = (*PeerService)(nil)

// NewPeerService creates the service.
func NewPeerService(peers *peering.Service) *PeerService {
	return &PeerService{peers: peers}
}

// ProbePeer implements localv1connect.PeerServiceHandler. Sync pairs no
// machines of its own since decision BI, so it is refused, as are AddPeer
// and AcceptPeer.
func (s *PeerService) ProbePeer(
	context.Context, *localv1.ProbePeerRequest,
) (*localv1.ProbePeerResponse, error) {
	return nil, peerError(peering.ErrPairedByLadulas)
}

// AddPeer implements localv1connect.PeerServiceHandler.
func (s *PeerService) AddPeer(
	context.Context, *localv1.AddPeerRequest,
) (*localv1.AddPeerResponse, error) {
	return nil, peerError(peering.ErrPairedByLadulas)
}

// AcceptPeer implements localv1connect.PeerServiceHandler.
func (s *PeerService) AcceptPeer(
	context.Context, *localv1.AcceptPeerRequest,
) (*localv1.AcceptPeerResponse, error) {
	return nil, peerError(peering.ErrPairedByLadulas)
}

// ForgetPeer implements localv1connect.PeerServiceHandler.
func (s *PeerService) ForgetPeer(
	ctx context.Context, req *localv1.ForgetPeerRequest,
) (*localv1.ForgetPeerResponse, error) {
	err := s.peers.Forget(ctx, req.GetId())
	if err != nil {
		return nil, peerError(err)
	}

	return &localv1.ForgetPeerResponse{}, nil
}

// ListPeers implements localv1connect.PeerServiceHandler.
func (s *PeerService) ListPeers(
	ctx context.Context, _ *localv1.ListPeersRequest,
) (*localv1.ListPeersResponse, error) {
	peers, err := s.peers.Store().List(ctx)
	if err != nil {
		return nil, peerError(err)
	}

	res := localv1.ListPeersResponse{
		Id:          s.peers.ID(),
		ProtocolMin: s.peers.Protocols().Min,
		ProtocolMax: s.peers.Protocols().Max,
	}

	for _, p := range peers {
		res.Peers = append(res.Peers, s.peerProto(p))
	}

	return &res, nil
}

func (s *PeerService) peerProto(p peering.Peer) *localv1.Peer {
	out := localv1.Peer{
		Id:              p.ID,
		Name:            p.Name,
		LastAddress:     p.LastAddress,
		ProtocolMin:     p.Protocols.Min,
		ProtocolMax:     p.Protocols.Max,
		ProtocolVersion: p.ProtocolVersion,
		NeedsUpgrade:    p.NeedsUpgrade(s.peers.Protocols()),
		LastError:       p.LastError,
		RequestedAt:     timestamppb.New(p.RequestedAt),
		Admin:           p.Admin,
	}

	switch p.State() {
	case peering.StatePending:
		out.State = localv1.PeerState_PEER_STATE_PENDING
	case peering.StateRequested:
		out.State = localv1.PeerState_PEER_STATE_REQUESTED
	case peering.StatePaired:
		out.State = localv1.PeerState_PEER_STATE_PAIRED
	}

	if !p.LastSeen.IsZero() {
		out.LastSeen = timestamppb.New(p.LastSeen)
	}

	return &out
}

func peerError(err error) error {
	code := connect.CodeInternal

	switch {
	case errors.Is(err, identity.ErrInvalidID),
		errors.Is(err, peering.ErrSelf):
		code = connect.CodeInvalidArgument
	case errors.Is(err, peering.ErrUnknownPeer):
		code = connect.CodeNotFound
	case errors.Is(err, peering.ErrPairedByLadulas),
		errors.Is(err, peering.ErrAdminFollowsTier),
		errors.Is(err, peering.ErrNotApproved):
		code = connect.CodeFailedPrecondition
	}

	return connect.NewError(code, err)
}
