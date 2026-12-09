package app

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// Remote administration between trusted machines (decision BF, which reversed
// decision K): this instance's control service served to them over the peer
// channel, and the local half that forwards a call the command line or the
// desktop application meant for one of them.

// adminHandler is the control service as the peer channel serves it. The node
// puts the tier check and the procedure list in front of it.
func (a *App) adminHandler() http.Handler {
	_, handler := ladulasv1connect.NewControlServiceHandler(&controlService{app: a})

	return handler
}

// adminProxy forwards a control call that names a peer.
//
// It is the uid-checked socket's caller asking, so this side checks nothing
// about the person; the far side checks that this machine is trusted, and the
// node that the procedure is on the list.
type adminProxy struct {
	app *App
}

func (p adminProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	node := p.app.Peer()
	if node == nil {
		writeAdminError(w, r, connect.NewError(connect.CodeFailedPrecondition,
			errors.New("peering is off or the store is sealed, so there is "+
				"no channel to administer another machine over")))

		return
	}

	record, err := p.app.findPeer(r.Header.Get(localapi.PeerHeader))
	if err != nil {
		writeAdminError(w, r, connect.NewError(connect.CodeNotFound, err))

		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeAdminError(w, r, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("read the call: %w", err)))

		return
	}

	resp, err := node.Administer(r.Context(), record.GetFingerprint(),
		r.URL.Path, r.Header, body)
	if err != nil {
		writeAdminError(w, r, err)

		return
	}

	for name, values := range resp.Header {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}

	w.WriteHeader(resp.Status)

	_, _ = w.Write(resp.Body)
}

// findPeer resolves a name or a fingerprint to a paired machine.
func (a *App) findPeer(nameOrFingerprint string) (*storepb.TrustRecord, error) {
	current := a.currentCore()
	if current == nil {
		return nil, errors.New("the store is sealed")
	}

	var byName *storepb.TrustRecord

	for _, record := range current.vault.Peers() {
		if record.GetFingerprint() == nameOrFingerprint {
			return record, nil
		}

		if record.GetName() == nameOrFingerprint {
			if byName != nil {
				return nil, fmt.Errorf("two paired machines are called %q; "+
					"name it by fingerprint", nameOrFingerprint)
			}

			byName = record
		}
	}

	if byName == nil {
		return nil, fmt.Errorf("no paired machine is called %q", nameOrFingerprint)
	}

	return byName, nil
}

func writeAdminError(w http.ResponseWriter, r *http.Request, err error) {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		ce = connect.NewError(connect.CodeUnavailable, err)
	}

	_ = connect.NewErrorWriter().Write(w, r, ce)
}
