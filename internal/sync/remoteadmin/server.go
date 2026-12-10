package remoteadmin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Server is the receiving end of remote admin: it authorizes, audits and
// runs calls that admin peers forwarded to this machine.
type Server struct {
	peers  *peering.Service
	audit  *Audit
	logger *slog.Logger
	ew     *connect.ErrorWriter

	mu sync.Mutex
	// inflight holds the cancel function of every call in progress, by
	// the peer that made it.
	inflight map[string]map[*inflightCall]struct{}
}

type inflightCall struct {
	cancel context.CancelCauseFunc
}

// NewServer creates the server. Revoking a peer's grant, or forgetting
// the peer, ends the calls it has in flight.
func NewServer(peers *peering.Service, audit *Audit, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	s := Server{
		peers:    peers,
		audit:    audit,
		logger:   logger,
		ew:       connect.NewErrorWriter(),
		inflight: make(map[string]map[*inflightCall]struct{}),
	}

	peers.OnAdminRevoked(s.cutOff)
	peers.OnForget(s.cutOff)

	return &s
}

// Handler wraps local, a mux of the local API services built with the
// Interceptor, as the admin mount. Mount it on the peer listener with
// peering.Service.HandleApproved, which identifies the caller by its
// certificate and checks that it is approved.
func (s *Server) Handler(local http.Handler) (string, http.Handler) {
	inner := http.StripPrefix(PathPrefix, local)

	return PathPrefix + "/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only calls that arrived on a local socket are forwarded; one
		// that asks to go further has come from a peer.
		if r.Header.Get(Header) != "" {
			_ = s.ew.Write(w, r, connect.NewError(connect.CodePermissionDenied, ErrSingleHop))

			return
		}

		caller, ok := peering.CallerFromContext(r.Context())
		if !ok {
			_ = s.ew.Write(w, r, connect.NewError(connect.CodeUnauthenticated,
				errors.New("no peer identity")))

			return
		}

		// The call is registered before the interceptor checks the
		// grant, so that a revoke either is seen by the check or
		// cancels the call.
		ctx, cancel := context.WithCancelCause(r.Context())
		done := s.track(caller.ID, cancel)

		defer done()

		inner.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) track(peer string, cancel context.CancelCauseFunc) func() {
	c := &inflightCall{cancel: cancel}

	s.mu.Lock()

	calls := s.inflight[peer]
	if calls == nil {
		calls = make(map[*inflightCall]struct{})
		s.inflight[peer] = calls
	}

	calls[c] = struct{}{}
	s.mu.Unlock()

	return func() {
		s.mu.Lock()
		delete(calls, c)

		if cur, ok := s.inflight[peer]; ok && len(cur) == 0 {
			delete(s.inflight, peer)
		}
		s.mu.Unlock()

		cancel(nil)
	}
}

// cutOff ends every call a peer has in flight.
func (s *Server) cutOff(peer string) {
	s.mu.Lock()

	var cancels []context.CancelCauseFunc

	for c := range s.inflight[peer] {
		cancels = append(cancels, c.cancel)
	}

	delete(s.inflight, peer)
	s.mu.Unlock()

	for _, cancel := range cancels {
		cancel(ErrRevoked)
	}

	if len(cancels) > 0 {
		s.logger.Info("ended remote admin calls of a peer that lost its grant",
			"peer", peer, "calls", len(cancels))
	}
}

// Interceptor authorizes and audits every call on the admin mount. Build
// the admin mount's handlers with it, and never the local socket's.
func (s *Server) Interceptor() connect.Interceptor {
	return &interceptor{s: s}
}

type interceptor struct{ s *Server }

func (i *interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		s := i.s
		procedure := req.Spec().Procedure

		id, caller := s.begin(ctx, procedure, requestJSON(req.Any()))

		err := s.authorize(ctx, caller, procedure, req.Any())

		var res connect.AnyResponse

		if err == nil {
			// Authorized: the call runs as if made on this machine's
			// own socket, on behalf of a peer this machine chose to
			// trust with admin.
			res, err = next(ctx, req)
		}

		err = revoked(ctx, err)
		s.finish(ctx, id, caller, procedure, err)

		return res, err
	}
}

func (i *interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

func (i *interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		s := i.s
		procedure := conn.Spec().Procedure

		id, caller := s.begin(ctx, procedure, "")

		err := s.authorize(ctx, caller, procedure, nil)
		if err == nil {
			err = next(ctx, &auditedConn{StreamingHandlerConn: conn, s: s, ctx: ctx, id: id})
		}

		err = revoked(ctx, err)
		s.finish(ctx, id, caller, procedure, err)

		return err
	}
}

// auditedConn records the request of a streaming call when the handler
// receives it.
type auditedConn struct {
	connect.StreamingHandlerConn

	s    *Server
	ctx  context.Context //nolint:containedctx // the call's, for the audit write
	id   int64
	seen bool
}

func (c *auditedConn) Receive(msg any) error {
	err := c.StreamingHandlerConn.Receive(msg)
	if err == nil && !c.seen && c.id != 0 {
		c.seen = true

		aerr := c.s.audit.SetRequest(context.WithoutCancel(c.ctx), c.id, requestJSON(msg))
		if aerr != nil {
			c.s.logger.Error("write remote admin audit entry", "err", aerr)
		}
	}

	return err //nolint:wrapcheck // the handler's own error
}

// revoked turns the end of a call whose grant was revoked into
// PERMISSION_DENIED, whatever the handler made of its cancelled context.
func revoked(ctx context.Context, err error) error {
	if errors.Is(context.Cause(ctx), ErrRevoked) {
		return connect.NewError(connect.CodePermissionDenied, ErrRevoked)
	}

	return err
}

func (s *Server) begin(ctx context.Context, procedure, request string) (int64, peering.Caller) {
	caller, _ := peering.CallerFromContext(ctx)

	var name string

	if p, err := s.peers.Store().Get(ctx, caller.ID); err == nil {
		name = p.Name
	}

	id, err := s.audit.Start(context.WithoutCancel(ctx), Entry{
		Started:   time.Now(),
		PeerID:    caller.ID,
		PeerName:  name,
		Procedure: procedure,
		Request:   request,
	})
	if err != nil {
		s.logger.ErrorContext(ctx, "write remote admin audit entry", "err", err)
	}

	return id, caller
}

func (s *Server) finish(ctx context.Context, id int64, caller peering.Caller, procedure string, err error) {
	code := "ok"

	var msg string

	if err != nil {
		code = connect.CodeOf(err).String()
		msg = err.Error()
	}

	s.logger.InfoContext(ctx, "remote admin call",
		"peer", caller.ID, "remote", caller.Remote, "procedure", procedure,
		"code", code, "err", err)

	if id == 0 {
		return
	}

	aerr := s.audit.Finish(context.WithoutCancel(ctx), id, time.Now(), code, msg)
	if aerr != nil {
		s.logger.ErrorContext(ctx, "complete remote admin audit entry", "err", aerr)
	}
}

// authorize checks a call against the grant, on every call, and refuses
// what is only ever done locally.
func (s *Server) authorize(ctx context.Context, caller peering.Caller, procedure string, msg any) error {
	if LocalOnly(procedure) {
		return connect.NewError(connect.CodePermissionDenied, ErrLocalOnly)
	}

	if grantsAdmin(msg) {
		return connect.NewError(connect.CodePermissionDenied, ErrGrantAdmin)
	}

	if errors.Is(context.Cause(ctx), ErrRevoked) {
		return connect.NewError(connect.CodePermissionDenied, ErrRevoked)
	}

	ok, err := s.peers.Store().IsAdmin(ctx, caller.ID)
	if err != nil {
		s.logger.ErrorContext(ctx, "check admin grant", "err", err)

		return connect.NewError(connect.CodeInternal, errors.New("could not check the admin grant"))
	}

	if !ok {
		return connect.NewError(connect.CodePermissionDenied, ErrNotAdmin)
	}

	return nil
}

func requestJSON(msg any) string {
	m, ok := msg.(proto.Message)
	if !ok || m == nil {
		return ""
	}

	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		return ""
	}

	return string(b)
}
