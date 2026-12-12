package app

import (
	"context"
	"maps"
	"slices"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/auditdb"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// What the Tools pages draw beside the configuration (decision BQ): which
// published servers are running, and for whom, and when each secret was
// last handed out. Both are computed here rather than in the window: the
// sessions are the broker's to say, over a channel only ladulasd holds, and
// the hand-outs would have the window scan the audit log on every drawing
// of a page — which it could, read-only, as the Activity page reads it, but
// one call is one round trip and one place that knows what counts.

// handedOutWindow is how many of the newest approvals of resolutions and
// runs the hand-out times are read from. A reference last handed out before
// them reads as never, which on a machine that approves a thousand requests
// a day is a few days back; it keeps the page from scanning a log that runs
// to hundreds of megabytes.
const handedOutWindow = 5000

// brokerStatusTimeout bounds the question to the broker, which answers from
// memory: a broker that takes longer is not one the page should wait for.
const brokerStatusTimeout = 2 * time.Second

// ToolsStatus is the running sessions and the last hand-outs.
func (s *controlService) ToolsStatus(
	ctx context.Context, _ *connect.Request[ladulasv1.ToolsStatusRequest],
) (*connect.Response[ladulasv1.ToolsStatusResponse], error) {
	out := &ladulasv1.ToolsStatusResponse{HandedOutWindow: handedOutWindow}

	bctx, cancel := context.WithTimeout(ctx, brokerStatusTimeout)
	defer cancel()

	// The broker's own list of what it is running; it names sessions and
	// no secret, and the call is ladulasd asking its own child.
	sessions, err := s.app.brokerClient().MCPSessions(bctx, connect.NewRequest(&ladulasv1.MCPSessionsRequest{}))
	if err != nil {
		out.SessionsError = err.Error()
	} else {
		out.Sessions = sessions.Msg.GetSessions()
	}

	handed, err := auditdb.HandedOut(s.app.Config.AuditPath(), handedOutWindow)
	if err != nil {
		out.HandedOutError = err.Error()
	}

	for _, ref := range slices.Sorted(maps.Keys(handed)) {
		out.HandedOut = append(out.HandedOut, &ladulasv1.SecretHandout{
			Ref: ref,
			At:  timestamppb.New(handed[ref]),
		})
	}

	return connect.NewResponse(out), nil
}
