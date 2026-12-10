package peer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"connectrpc.com/connect"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/transport"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// Remote administration between trusted machines (decision BF, which reversed
// decision K).
//
// K made the uid-checked control socket the whole management surface and kept
// the peer channel out of it, because a peer that could approve was not
// thereby somebody to hand configuration to. The tiers remove the gap K was
// guarding: every machine that approves is a trusted machine, and trusted
// machines are ones you would hand a shell to. So a trusted machine may now
// call this one's control service over the peer channel — the desktop
// application managing a headless box, a phone pinning execution — and an
// agent machine may administer nothing, itself through a peer included.
//
// What it may call is a list, not the whole service. The control socket's
// uid check stood for "this is the person at this machine", and some calls
// mean exactly that: setting up and unlocking the store, the keychain, moving
// key material, deciding a request as a local one, resolving an env file into
// the caller's hands, pairing. Those stay on the socket. Everything else a
// person administering the machine needs is here.

// AdminPrefix is the path the control service is mounted under on the peer
// channel, the same path it has on the socket.
const AdminPrefix = "/" + ladulasv1connect.ControlServiceName + "/"

// maxAdminBytes bounds an administration call, the control socket's limit.
const maxAdminBytes = 8 << 20

// adminProcedures are the control calls a trusted peer may make.
var adminProcedures = map[string]bool{
	ladulasv1connect.ControlServiceStatusProcedure:              true,
	ladulasv1connect.ControlServiceLockProcedure:                true,
	ladulasv1connect.ControlServicePeerListenProcedure:          true,
	ladulasv1connect.ControlServiceSetPeerListenProcedure:       true,
	ladulasv1connect.ControlServiceTunnelProcedure:              true,
	ladulasv1connect.ControlServiceSetTunnelProcedure:           true,
	ladulasv1connect.ControlServiceListStoredKeysProcedure:      true,
	ladulasv1connect.ControlServiceSetKeyEnabledProcedure:       true,
	ladulasv1connect.ControlServiceSetKeyAgentUseProcedure:      true,
	ladulasv1connect.ControlServiceListGrantsProcedure:          true,
	ladulasv1connect.ControlServiceRevokeGrantProcedure:         true,
	ladulasv1connect.ControlServiceListDelegationsProcedure:     true,
	ladulasv1connect.ControlServiceListEndorsementsProcedure:    true,
	ladulasv1connect.ControlServiceListPendingPairingsProcedure: true,
	ladulasv1connect.ControlServiceRenamePeerProcedure:          true,
	ladulasv1connect.ControlServiceRevokePeerProcedure:          true,
	ladulasv1connect.ControlServiceSetPeerDirectionsProcedure:   true,
	ladulasv1connect.ControlServiceSettingsProcedure:            true,
	ladulasv1connect.ControlServiceSetSignTimeoutProcedure:      true,
	ladulasv1connect.ControlServiceReloadProcedure:              true,
	// Reading the tool rules, never writing them. Decision BC keeps the
	// rule writes (SaveToolRule, DeleteToolRule, SetReadOnlyAutoApprove)
	// on the socket: the phone is a trusted machine, nothing on a record
	// tells it from a laptop, and a phone may approve once but never write
	// a rule. The first cut of BF listed all three here, which let any
	// trusted peer, a phone included, plant an allow rule; do not put them
	// back without a way to keep the phone out.
	ladulasv1connect.ControlServiceToolRulesProcedure:          true,
	ladulasv1connect.ControlServiceListSecretsProcedure:        true,
	ladulasv1connect.ControlServiceCredentialImportsProcedure:  true,
	ladulasv1connect.ControlServiceExecutingHoldersProcedure:   true,
	ladulasv1connect.ControlServicePinExecutingHolderProcedure: true,
	ladulasv1connect.ControlServiceTakeExecutionProcedure:      true,
}

// MayAdminister reports whether a control procedure is one a trusted peer may
// call over the peer channel.
func MayAdminister(procedure string) bool {
	return adminProcedures[procedure]
}

type adminKey struct{}

// AdministeredBy returns the trusted peer an administration call came from,
// for the embedder's control service to log and to refuse what it must.
func AdministeredBy(ctx context.Context) (*storepb.TrustRecord, bool) {
	record, ok := ctx.Value(adminKey{}).(*storepb.TrustRecord)

	return record, ok
}

// adminHandler gates the embedder's control service.
func (n *Node) adminHandler(inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record, err := n.administrator(r.Context(), r.URL.Path)
		if err != nil {
			writeConnectError(w, r, err)

			return
		}

		n.log.Info("administered by a trusted machine",
			"peer", record.GetName(), "procedure", r.URL.Path)

		r.Body = http.MaxBytesReader(w, r.Body, maxAdminBytes)

		inner.ServeHTTP(w, r.WithContext(
			context.WithValue(r.Context(), adminKey{}, record)))
	})
}

// administrator is the chokepoint for administration: a paired peer whose
// record names it a trusted machine, calling a procedure on the list.
func (n *Node) administrator(ctx context.Context, procedure string) (*storepb.TrustRecord, error) {
	identity := transport.PeerFrom(ctx)
	if identity == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated,
			errors.New("the connection is not authenticated"))
	}

	peer := identity.Fingerprint

	record, ok := n.trust.Peer(peer)
	if !ok {
		return nil, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%s is not a paired peer", peer))
	}

	if !trust.Administers(record) {
		return nil, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%q may not administer this instance: only a trusted "+
				"machine paired with its tier may (an agent machine, or a "+
				"pairing older than tiers, is re-paired as trusted to get it)",
				record.GetName()))
	}

	if !MayAdminister(procedure) {
		return nil, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%s is not done over the peer channel; it is for "+
				"somebody at the machine", strings.TrimPrefix(procedure, AdminPrefix)))
	}

	n.saw(peer)

	return record, nil
}

// writeConnectError answers a refused call the way connect-go would have.
func writeConnectError(w http.ResponseWriter, r *http.Request, err error) {
	var ce *connect.Error
	if !errors.As(err, &ce) {
		ce = connect.NewError(connect.CodeInternal, err)
	}

	_ = connect.NewErrorWriter().Write(w, r, ce)
}

// AdminResponse is an administration call's answer as it came back.
type AdminResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// adminHeaders are the request headers an administration call carries across:
// the Connect protocol's own and nothing else, so nothing the local caller set
// for its socket leaks onto the channel.
var adminHeaders = []string{
	"Content-Type", "Connect-Protocol-Version", "Connect-Timeout-Ms",
	"Content-Encoding", "Connect-Content-Encoding", "Accept-Encoding",
	"Connect-Accept-Encoding",
}

// Administer makes one unary control call on the trusted machine with the
// given fingerprint, as this one: the local half of remote administration,
// for a control socket that forwards a call it was asked to send elsewhere.
func (n *Node) Administer(
	ctx context.Context, fingerprint, procedure string, header http.Header, body []byte,
) (*AdminResponse, error) {
	if !MayAdminister(procedure) {
		return nil, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("%s is not done over the peer channel; run it on the "+
				"machine itself", strings.TrimPrefix(procedure, AdminPrefix)))
	}

	record, err := n.peerRecord(fingerprint)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	var out *AdminResponse

	err = n.call(ctx, record, func(ctx context.Context, client *http.Client, baseURL string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			baseURL+procedure, bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("build the call: %w", err)
		}

		for _, name := range adminHeaders {
			for _, value := range header.Values(name) {
				req.Header.Add(name, value)
			}
		}

		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("call %s: %w", record.GetName(), err)
		}

		defer func() { _ = resp.Body.Close() }()

		data, err := io.ReadAll(io.LimitReader(resp.Body, maxAdminBytes))
		if err != nil {
			return fmt.Errorf("read %s's answer: %w", record.GetName(), err)
		}

		out = &AdminResponse{Status: resp.StatusCode, Header: resp.Header, Body: data}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// TakeExecutionAt asks the trusted machine with the given fingerprint to take
// execution for the agent machines it answers for — or with claim false to
// hand it back — over remote administration. It is how a phone, which has no
// link to the agent machines, pins the executing holder (decision BF).
func (n *Node) TakeExecutionAt(
	ctx context.Context, fingerprint string, claim bool,
) (*ladulasv1.TakeExecutionResponse, error) {
	record, err := n.peerRecord(fingerprint)
	if err != nil {
		return nil, err
	}

	var out *ladulasv1.TakeExecutionResponse

	err = n.call(ctx, record, func(ctx context.Context, client *http.Client, baseURL string) error {
		resp, err := ladulasv1connect.NewControlServiceClient(client, baseURL).TakeExecution(ctx,
			connect.NewRequest(&ladulasv1.TakeExecutionRequest{Claim: claim}))
		if err != nil {
			return fmt.Errorf("ask %s to take execution: %w", record.GetName(), err)
		}

		out = resp.Msg

		return nil
	})

	return out, err
}
