package app

import (
	"context"
	"errors"
	"net/http"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/child"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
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

// ChildSpecs are the children this instance starts: the sync process, with
// the sync route its calls are served with.
func (a *App) ChildSpecs() []child.Spec {
	// Where the children find their files and sockets is this instance's,
	// whatever flags it was started with, so that a scratch instance's
	// children never land in the user's runtime directory.
	env := []string{
		"LADULAS_SOCK=" + a.Config.ControlSocket,
		"LADULAS_CONFIG_DIR=" + a.Config.ConfigDir,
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
	}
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

// childStatus is the children for Status.
func (a *App) childStatus() []*ladulasv1.ChildStatus {
	kids := a.children()
	if kids == nil {
		return nil
	}

	return kids.Status()
}
