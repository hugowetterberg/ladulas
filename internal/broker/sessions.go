package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The sessions of published servers running here now (decision BQ), for the
// MCP servers page's status: which server, for whom, since when. Only the
// names are kept; nothing a session carries.

// runningSessions is the broker's list of open sessions.
type runningSessions struct {
	mu   sync.Mutex
	open map[*runningSession]struct{}
}

type runningSession struct {
	server, session, machine string
	started                  time.Time

	mu     sync.Mutex
	client string
}

// track adds an opened session; the function it returns takes it out.
func (r *runningSessions) track(open *ladulasv1.MCPSessionOpen, now time.Time) (*runningSession, func()) {
	s := &runningSession{
		server:  open.GetServer(),
		session: open.GetSession(),
		machine: open.GetAgent().GetMachine(),
		started: now,
		client:  clientName(open.GetInitializeParams()),
	}

	r.mu.Lock()
	if r.open == nil {
		r.open = map[*runningSession]struct{}{}
	}

	r.open[s] = struct{}{}
	r.mu.Unlock()

	return s, func() {
		r.mu.Lock()
		delete(r.open, s)
		r.mu.Unlock()
	}
}

// list is the open sessions, oldest first.
func (r *runningSessions) list() []*ladulasv1.RunningMCPSession {
	r.mu.Lock()
	sessions := make([]*runningSession, 0, len(r.open))

	for s := range r.open {
		sessions = append(sessions, s)
	}
	r.mu.Unlock()

	slices.SortFunc(sessions, func(a, b *runningSession) int {
		return cmp.Or(a.started.Compare(b.started), cmp.Compare(a.server, b.server))
	})

	out := make([]*ladulasv1.RunningMCPSession, 0, len(sessions))

	for _, s := range sessions {
		s.mu.Lock()
		client := s.client
		s.mu.Unlock()

		out = append(out, &ladulasv1.RunningMCPSession{
			Server:  s.server,
			Session: s.session,
			Machine: s.machine,
			Client:  client,
			Started: timestamppb.New(s.started),
		})
	}

	return out
}

// sawInitialize records the client's name from its initialize params.
func (s *runningSession) sawInitialize(params json.RawMessage) {
	if s == nil {
		return
	}

	if name := clientName(params); name != "" {
		s.mu.Lock()
		s.client = name
		s.mu.Unlock()
	}
}

// clientName is an initialize's clientInfo.name, empty when it has none.
func clientName(params []byte) string {
	if len(params) == 0 {
		return ""
	}

	var p struct {
		ClientInfo struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}

	if err := json.Unmarshal(params, &p); err != nil {
		return ""
	}

	return p.ClientInfo.Name
}

// MCPSessions lists the sessions of published servers running here.
func (s *Service) MCPSessions(
	_ context.Context, _ *connect.Request[ladulasv1.MCPSessionsRequest],
) (*connect.Response[ladulasv1.MCPSessionsResponse], error) {
	return connect.NewResponse(&ladulasv1.MCPSessionsResponse{Sessions: s.running.list()}), nil
}
