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

// ChildSpecs are the children this instance starts.
func (a *App) ChildSpecs() []child.Spec {
	return nil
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
