package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// Proxied MCP sessions between an agent machine and the executing trusted
// machine (decision BG). ladulasd carries the frames and inspects none of
// them: the broker that runs the server decides every call.

// mcpOpenTimeout bounds how long a session waits for a trusted machine to
// take it. The shim retries on its own schedule, so a short wait here is a
// prompt "nobody yet" rather than a lost session.
const mcpOpenTimeout = 30 * time.Second

// errMovedBeforeOpen is an opening abandoned because the pin moved.
var errMovedBeforeOpen = errors.New("the executing machine moved before the session opened")

// RemoteMCPSession carries an MCP session to the executing trusted machine.
//
// Unlike a run, a session outlives its decision: it is "decided" once the
// far side has answered the opening, and from then on a move of the pin ends
// it, so that the shim opens it again — on the new machine, with the
// recorded handshake — which is docat's re-homing.
func (s *controlService) RemoteMCPSession(
	ctx context.Context,
	stream *connect.BidiStream[ladulasv1.MCPSessionRequest, ladulasv1.MCPSessionResponse],
) error {
	if _, err := s.vault(); err != nil {
		// Said as a refusal that names the reason, so that the shim
		// answers the calls waiting on it at once instead of holding them
		// for their whole timeout while nobody can unlock anything from
		// there.
		if errors.Is(s.app.noStoreError(), ErrSealed) {
			return stream.Send(&ladulasv1.MCPSessionResponse{Frame: &ladulasv1.MCPSessionResponse_Refused{
				Refused: &ladulasv1.MCPSessionRefused{
					By: sealedName(s.app.Config.InstanceName), Reason: ErrSealed.Error(), Sealed: true,
				},
			}})
		}

		return err
	}

	node := s.app.Peer()
	if node == nil {
		return connect.NewError(connect.CodeFailedPrecondition, errNoHolder)
	}

	first, err := stream.Receive()
	if err != nil {
		return fmt.Errorf("read the session's opening: %w", err)
	}

	if first.GetOpen() == nil {
		return connect.NewError(connect.CodeInvalidArgument,
			errors.New("a session starts with its opening"))
	}

	// The agent is named by the trusted machine from the channel's proof.
	first.GetOpen().Agent = nil

	skip := map[string]bool{}

	for {
		var holder *peer.Holder

		order, _ := s.app.executingOrder()
		for i := range order {
			if order[i].Online && !skip[order[i].Fingerprint] {
				holder = &order[i]

				break
			}
		}

		// Nobody up is said at once rather than waited out: the shim is the
		// side that waits, and it asks again every second, as it did while
		// docat had no HPC attached.
		if holder == nil {
			return connect.NewError(connect.CodeFailedPrecondition, errNoHolder)
		}

		opened, err := s.mcpSessionOn(ctx, node, *holder, first, stream)
		if opened || ctx.Err() != nil {
			return err
		}

		if errors.Is(err, errMovedBeforeOpen) {
			clear(skip)

			continue
		}

		s.app.log.Warn("a trusted machine could not take an MCP session; trying the next",
			"holder", holder.Name, "error", fmt.Sprint(err))

		skip[holder.Fingerprint] = true
	}
}

// mcpSessionOn runs the session on one trusted machine, reporting whether it
// answered the opening. Once it has, a move of the pin ends the session.
func (s *controlService) mcpSessionOn(
	ctx context.Context, node *peer.Node, holder peer.Holder,
	first *ladulasv1.MCPSessionRequest,
	stream *connect.BidiStream[ladulasv1.MCPSessionRequest, ladulasv1.MCPSessionResponse],
) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	moved := s.app.execution.wait()

	openCtx, openCancel := context.WithTimeout(ctx, mcpOpenTimeout)
	defer openCancel()

	var opened atomic.Bool

	go func() {
		select {
		case <-moved:
			cancel()
		case <-openCtx.Done():
			// An opening that takes too long is a machine that cannot take
			// the session; once opened, only the session's end stops this.
			if !opened.Load() && ctx.Err() == nil {
				cancel()

				return
			}

			select {
			case <-moved:
				cancel()
			case <-ctx.Done():
			}
		}
	}()

	err := node.MCPSessionOn(ctx, holder.Fingerprint, first, peer.MCPFrames{
		Receive: stream.Receive,
		Send: func(msg *ladulasv1.MCPSessionResponse) error {
			if open := msg.GetOpened(); open != nil {
				opened.Store(true)

				if open.GetExecutor() == "" {
					open.Executor = holder.Name
				}
			}

			if msg.GetRefused() != nil {
				opened.Store(true)
			}

			return stream.Send(msg)
		},
	})

	select {
	case <-moved:
		if opened.Load() {
			s.app.log.Info("the executing machine moved; ending the MCP session so it opens there",
				"server", first.GetOpen().GetServer(), "from", holder.Name)

			return true, nil
		}

		return false, errMovedBeforeOpen
	default:
	}

	return opened.Load(), err
}

var _ peer.MCPSessions = credentialsHandler{}

// MCPSession hands an agent machine's MCP session to the broker, which asks
// this instance's engine about every call before the server sees it.
func (c credentialsHandler) MCPSession(
	ctx context.Context, _ *storepb.TrustRecord,
	open *ladulasv1.MCPSessionRequest, frames peer.MCPFrames,
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream := c.app.brokerClient().MCPSession(ctx)

	if err := stream.Send(open); err != nil && !errors.Is(err, io.EOF) {
		return connect.NewError(connect.CodeUnavailable, fmt.Errorf("reach the broker: %w", err))
	}

	go func() {
		for {
			msg, err := frames.Receive()
			if err != nil {
				_ = stream.CloseRequest()

				return
			}

			if err := stream.Send(msg); err != nil {
				return
			}
		}
	}()

	for {
		msg, err := stream.Receive()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return connect.NewError(connect.CodeUnavailable, fmt.Errorf("the broker: %w", err))
		}

		if err := frames.Send(msg); err != nil {
			return err
		}
	}
}

// publishedHTTPServer reports whether this machine's broker publishes server
// as a remote HTTP server, which is the only thing its token is for.
func (s *controlService) publishedHTTPServer(server string) error {
	file, err := broker.ReadServerFile(filepath.Join(s.app.Config.BrokerConfigDir(), broker.ServersFile))
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}

	entry, ok := file.MCPServers[server]
	if !ok || entry.Kind() != broker.ServerHTTP {
		return connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%q is not a remote MCP server this machine publishes", server))
	}

	return nil
}

// MCPToken hands the broker a published remote server's OAuth token.
//
// This gives a credential out over the control socket, which is safe here for
// the reasons the socket is: only this user's processes reach it (the uid
// check), and the token goes only for a server this machine's own mcp.json
// publishes as remote HTTP — the server the broker will use it against, after
// asking the engine about every call. It is not on the remote administration
// list, so no other machine can ask for it.
func (s *controlService) MCPToken(
	_ context.Context, req *connect.Request[ladulasv1.MCPTokenRequest],
) (*connect.Response[ladulasv1.MCPTokenResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	if err := s.publishedHTTPServer(req.Msg.GetServer()); err != nil {
		return nil, err
	}

	token, found := vault.BrokerToken(req.Msg.GetServer())

	return connect.NewResponse(&ladulasv1.MCPTokenResponse{TokenJson: token, Found: found}), nil
}

// SaveMCPToken keeps a published remote server's OAuth token.
func (s *controlService) SaveMCPToken(
	_ context.Context, req *connect.Request[ladulasv1.SaveMCPTokenRequest],
) (*connect.Response[ladulasv1.SaveMCPTokenResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	if err := s.publishedHTTPServer(req.Msg.GetServer()); err != nil {
		return nil, err
	}

	if !json.Valid(req.Msg.GetTokenJson()) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a token is JSON"))
	}

	if _, err := vault.PutBrokerToken(req.Msg.GetServer(), req.Msg.GetTokenJson(), true); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&ladulasv1.SaveMCPTokenResponse{}), nil
}

// sealedName is what a sealed instance calls itself: its name lives in the
// store, so the configured one, or the host's.
func sealedName(configured string) string {
	if configured != "" {
		return configured
	}

	if host, err := os.Hostname(); err == nil {
		return host
	}

	return "this machine"
}
