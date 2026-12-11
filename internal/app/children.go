package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
)

// ladulasd's children (decision BO): the sync process and the broker, each
// this binary run again, each reached over its own standard input and
// output. What the App asks of them is behind Children, so that a test can
// hand it children started in-process and `ladulas agent`, which starts
// none, can hand it nothing.

// Children is the supervisor of this instance's children.
type Children interface {
	Status() []*ladulasv1.ChildStatus
	Control(name string, action ladulasv1.ChildAction) (*ladulasv1.ChildStatus, error)
	// Transport carries a call to the named child's own services.
	Transport(name string) http.RoundTripper
}

// SetChildren attaches the supervisor of this instance's children. It is
// set once, before Serve.
func (a *App) SetChildren(c Children) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.kids = c
}

func (a *App) children() Children {
	a.mu.RLock()
	defer a.mu.RUnlock()

	return a.kids
}

// ErrNoChildren is a call for a child on an instance that starts none.
var ErrNoChildren = errors.New("this instance starts no sync process and no broker; ladulasd does")

// childTransport carries a call to the named child, over whichever process
// is current when the call is made.
func (a *App) childTransport(name string) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		kids := a.children()
		if kids == nil {
			return nil, ErrNoChildren
		}

		return kids.Transport(name).RoundTrip(req) //nolint:wrapcheck // a transport passes the error through as it came
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// brokerClient is the broker's BrokerService, over its channel.
func (a *App) brokerClient() ladulasv1connect.BrokerServiceClient {
	return ladulasv1connect.NewBrokerServiceClient(
		&http.Client{Transport: a.childTransport(child.Broker)}, "http://broker.ladulas.local")
}

// ChildSpecs are the children this instance starts: the sync process, with
// the sync route its calls are served with, and the broker, with the part of
// the control service it calls.
func (a *App) ChildSpecs() []child.Spec {
	// Where the children find their files and sockets is this instance's,
	// whatever flags it was started with, so that a scratch instance's
	// children never land in the user's runtime directory.
	env := []string{
		"LADULAS_SOCK=" + a.Config.ControlSocket,
		"LADULAS_CONFIG_DIR=" + a.Config.ConfigDir,
	}

	brokerEnv := slices.Clone(env)
	if a.Config.BrokerSocket != "" {
		brokerEnv = append(brokerEnv, "LADULAS_BROKER_SOCK="+a.Config.BrokerSocket)
	}

	return []child.Spec{
		{
			Name:       child.Sync,
			Identifier: "ladulas-sync",
			Args:       []string{"child", child.Sync},
			Env:        env,
			Unit:       "ladulas-sync.service",
			Handler:    a.syncRouteHandler(),
		},
		{
			Name:       child.Broker,
			Identifier: "ladulas-broker",
			Args:       []string{"child", child.Broker},
			Env:        brokerEnv,
			Unit:       "ladulas-broker.service",
			Handler:    a.brokerCallsHandler(),
		},
	}
}

// brokerProcedures are the control calls the broker makes, and the only
// ones its channel answers. Over the control socket it could make any call
// a process of this user can; the channel is narrower than the socket it
// replaced, because it can be.
var brokerProcedures = []string{
	ladulasv1connect.ControlServiceStatusProcedure,
	ladulasv1connect.ControlServiceRequestDecisionProcedure,
	ladulasv1connect.ControlServiceRemoteExecProcedure,
	ladulasv1connect.ControlServiceRemoteMCPSessionProcedure,
	ladulasv1connect.ControlServiceMCPTokenProcedure,
	ladulasv1connect.ControlServiceSaveMCPTokenProcedure,
}

// brokerCallsHandler is what the broker's channel serves: the control
// service, for the calls in brokerProcedures.
func (a *App) brokerCallsHandler() http.Handler {
	control := a.Local.Handler()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slices.Contains(brokerProcedures, r.URL.Path) {
			a.writeConnect(w, r, connect.NewError(connect.CodePermissionDenied,
				fmt.Errorf("the broker's channel does not carry %s", r.URL.Path)))

			return
		}

		// A call over the channel is this machine's own; naming a peer
		// would send it on as remote administration (decision BF).
		r.Header.Del(localapi.PeerHeader)

		control.ServeHTTP(w, r)
	})
}

// ChildControl stops, starts or restarts a child.
func (s *controlService) ChildControl(
	_ context.Context, req *connect.Request[ladulasv1.ChildControlRequest],
) (*connect.Response[ladulasv1.ChildControlResponse], error) {
	kids := s.app.children()
	if kids == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, ErrNoChildren)
	}

	if req.Msg.GetAction() == ladulasv1.ChildAction_CHILD_ACTION_UNSPECIFIED {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("say whether to stop or start it"))
	}

	st, err := kids.Control(req.Msg.GetName(), req.Msg.GetAction())
	if errors.Is(err, child.ErrUnknownChild) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&ladulasv1.ChildControlResponse{Child: st}), nil
}

// ChildStatus is the children as the supervisor sees them now, for Status
// and the metrics port; none on an instance that starts none.
func (a *App) ChildStatus() []*ladulasv1.ChildStatus {
	kids := a.children()
	if kids == nil {
		return nil
	}

	return kids.Status()
}
