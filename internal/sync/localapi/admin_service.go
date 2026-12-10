package localapi

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/remoteadmin"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// AdminService implements localv1connect.AdminServiceHandler: admin
// grants and the audit log of remote admin calls.
//
// GrantAdmin and RevokeAdmin are refused when forwarded, both by the
// forwarder and by the receiving peer (remoteadmin.LocalOnly), so they
// only ever run for a caller on this machine's own socket.
type AdminService struct {
	peers *peering.Service
	audit *remoteadmin.Audit
}

var _ localv1connect.AdminServiceHandler = (*AdminService)(nil)

// NewAdminService creates the service.
func NewAdminService(peers *peering.Service, audit *remoteadmin.Audit) *AdminService {
	return &AdminService{peers: peers, audit: audit}
}

// GrantAdmin implements localv1connect.AdminServiceHandler.
func (s *AdminService) GrantAdmin(
	ctx context.Context, req *localv1.GrantAdminRequest,
) (*localv1.GrantAdminResponse, error) {
	err := s.peers.GrantAdmin(ctx, req.GetId())
	if err != nil {
		return nil, peerError(err)
	}

	return &localv1.GrantAdminResponse{}, nil
}

// RevokeAdmin implements localv1connect.AdminServiceHandler.
func (s *AdminService) RevokeAdmin(
	ctx context.Context, req *localv1.RevokeAdminRequest,
) (*localv1.RevokeAdminResponse, error) {
	err := s.peers.RevokeAdmin(ctx, req.GetId())
	if err != nil {
		return nil, peerError(err)
	}

	return &localv1.RevokeAdminResponse{}, nil
}

// ListAuditLog implements localv1connect.AdminServiceHandler.
func (s *AdminService) ListAuditLog(
	ctx context.Context, req *localv1.ListAuditLogRequest,
) (*localv1.ListAuditLogResponse, error) {
	limit := int(req.GetLimit())
	if limit <= 0 {
		limit = 100
	}

	limit = min(limit, 10000)

	entries, err := s.audit.List(ctx, limit, req.GetBeforeId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	res := localv1.ListAuditLogResponse{}

	for _, e := range entries {
		res.Entries = append(res.Entries, auditProto(e))
	}

	return &res, nil
}

// auditBatch caps the entries sent in one WatchAuditLog message.
const auditBatch = 256

// WatchAuditLog implements localv1connect.AdminServiceHandler.
func (s *AdminService) WatchAuditLog(
	ctx context.Context, req *localv1.WatchAuditLogRequest,
	stream *connect.ServerStream[localv1.WatchAuditLogResponse],
) error {
	seq := req.GetAfterSeq()
	first := true

	for {
		changed := s.audit.Changed()

		entries, err := s.audit.After(ctx, seq, auditBatch)
		if err != nil {
			if ctx.Err() != nil {
				return connect.NewError(connect.CodeCanceled, ctx.Err())
			}

			return connect.NewError(connect.CodeInternal, err)
		}

		// The first message goes out even when empty, so that the
		// caller knows the stream is open.
		if len(entries) > 0 || first {
			msg := localv1.WatchAuditLogResponse{}

			for _, e := range entries {
				msg.Entries = append(msg.Entries, auditProto(e))
				seq = e.Seq
			}

			err := stream.Send(&msg)
			if err != nil {
				return err //nolint:wrapcheck // the stream's own error
			}

			first = false

			if len(entries) == auditBatch {
				continue
			}
		}

		select {
		case <-ctx.Done():
			return connect.NewError(connect.CodeCanceled, errors.New("stream ended"))
		case <-changed:
		}
	}
}

func auditProto(e remoteadmin.Entry) *localv1.AuditEntry {
	out := localv1.AuditEntry{
		Id:        e.ID,
		Seq:       e.Seq,
		Started:   timestamppb.New(e.Started),
		PeerId:    e.PeerID,
		PeerName:  e.PeerName,
		Procedure: e.Procedure,
		Request:   e.Request,
		Code:      e.Code,
		Error:     e.Error,
	}

	if !e.Finished.IsZero() {
		out.Finished = timestamppb.New(e.Finished)
	}

	return &out
}
