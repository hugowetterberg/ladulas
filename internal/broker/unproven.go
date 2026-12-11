package broker

import (
	"context"

	"connectrpc.com/connect"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Unproven is the broker socket's interceptor: it clears machine_proven on
// every agent context a request carries in. Only ladulasd, relaying over
// the broker's channel for a machine the peer channel proved, may say an
// agent machine is proven; a program that reaches the socket may name any
// machine, and a card draws that as its word.
type Unproven struct{}

var _ connect.Interceptor = Unproven{}

// WrapUnary implements connect.Interceptor.
func (Unproven) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
		unprove(req.Any())

		return next(ctx, req)
	}
}

// WrapStreamingClient implements connect.Interceptor; the socket is served,
// never dialled, so there is nothing to do.
func (Unproven) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}

// WrapStreamingHandler implements connect.Interceptor.
func (Unproven) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, conn connect.StreamingHandlerConn) error {
		return next(ctx, unprovenConn{conn})
	}
}

type unprovenConn struct {
	connect.StreamingHandlerConn
}

func (c unprovenConn) Receive(msg any) error {
	err := c.StreamingHandlerConn.Receive(msg)
	if err == nil {
		unprove(msg)
	}

	return err
}

// unprove clears the proof on whichever agent context msg carries.
func unprove(msg any) {
	var agent *ladulasv1.AgentContext

	switch m := msg.(type) {
	case *ladulasv1.ExecRequest:
		agent = m.GetAgent()
	case *ladulasv1.MCPSessionRequest:
		agent = m.GetOpen().GetAgent()
	}

	if agent != nil {
		agent.MachineProven = false
	}
}
