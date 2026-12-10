// Package localapi implements the local API, served on the daemon's unix
// socket for the desktop app and the CLI.
//
// The local API keeps to unary and server-streaming RPCs: the socket speaks
// plain HTTP/1.1, and bidi streaming would need HTTP/2 without TLS on both
// ends.
package localapi

import (
	"context"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// DaemonInfo is what DaemonService reports about the running daemon.
type DaemonInfo struct {
	Version       string
	PID           int
	StateDir      string
	ConfigDir     string
	SchemaVersion string
	Started       time.Time
	// ID is the machine's peer identity, its certificate fingerprint.
	ID string
	// Name is announced to peers.
	Name string
	// PeerAddress is where the peer listener is bound.
	PeerAddress string
	ProtocolMin uint32
	ProtocolMax uint32
}

// DaemonService implements localv1connect.DaemonServiceHandler.
type DaemonService struct {
	info DaemonInfo
}

var _ localv1connect.DaemonServiceHandler = (*DaemonService)(nil)

// NewDaemonService creates the service.
func NewDaemonService(info DaemonInfo) *DaemonService {
	return &DaemonService{info: info}
}

// GetInfo implements localv1connect.DaemonServiceHandler.
func (s *DaemonService) GetInfo(
	_ context.Context, _ *localv1.GetInfoRequest,
) (*localv1.GetInfoResponse, error) {
	return &localv1.GetInfoResponse{
		Version:       s.info.Version,
		Pid:           int32(s.info.PID), //nolint:gosec // PIDs fit in int32
		StateDir:      s.info.StateDir,
		ConfigDir:     s.info.ConfigDir,
		SchemaVersion: s.info.SchemaVersion,
		Started:       timestamppb.New(s.info.Started),
		Id:            s.info.ID,
		Name:          s.info.Name,
		PeerAddress:   s.info.PeerAddress,
		ProtocolMin:   s.info.ProtocolMin,
		ProtocolMax:   s.info.ProtocolMax,
	}, nil
}
