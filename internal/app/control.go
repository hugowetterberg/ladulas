package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/discovery"
	"github.com/hugowetterberg/ladulas/pkg/agent"
	"github.com/hugowetterberg/ladulas/pkg/approval"
	"github.com/hugowetterberg/ladulas/pkg/keystore"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// controlService is the instance's complete management surface (§14), and the
// only way anything outside this process touches the store.
//
// It sits here rather than on the peer node because most of it is the peer
// node's, but the calls that matter when nothing else works are not: Status,
// Unlock and Initialize have to be answerable by an instance whose store is
// sealed or has never been created, and in neither case is there a node to
// answer them. So the service is the instance's, it answers those itself, and
// everything else it hands to the node when there is one — which is also,
// exactly, the surface shrinking to what needs no store.
type controlService struct {
	ladulasv1connect.UnimplementedControlServiceHandler

	app *App
}

var _ ladulasv1connect.ControlServiceHandler = (*controlService)(nil)

// peerControl is the node, or the reason there is not one. Every call below
// that needs the store goes through it or through vault, which is what keeps
// the reduced surfaces exactly as wide as they are documented to be.
func (s *controlService) peerControl() (*peer.Node, error) {
	node := s.app.Peer()
	if node != nil {
		return node, nil
	}

	if !s.app.Unsealed() {
		return nil, connect.NewError(
			connect.CodeFailedPrecondition, s.app.noStoreError())
	}

	return nil, connect.NewError(connect.CodeFailedPrecondition, ErrPeeringOff)
}

// vault is the open store, or the reason there is not one: sealed, or never
// created. The two want different things done about them, so they are different
// answers rather than one.
func (s *controlService) vault() (*keystore.Vault, error) {
	vault := s.app.Vault()
	if vault == nil {
		return nil, connect.NewError(
			connect.CodeFailedPrecondition, s.app.noStoreError())
	}

	return vault, nil
}

// wrapping is what an unlock can use: whether the store has a passphrase
// wrapping, and whether it is enrolled to unlock from the keychain. Sealed,
// the wrapping is read from the file beside the store and enrolment is not
// known, so it is false — Status and Observe's lock topic say it alike.
func (s *controlService) wrapping() (passphrase, keyring bool) {
	vault := s.app.Vault()
	if vault == nil {
		return keystore.Exists(s.app.Config.DataDir), false
	}

	return vault.HasPassphraseWrapping(), vault.KeyringEnrolled()
}

// identity is the instance's name and fingerprint as Status and Observe's
// lock topic say them: from the store while it is open, and from the face
// written beside it while it is sealed, which is display and nothing else.
func (s *controlService) identity() (name, fingerprint string) {
	vault := s.app.Vault()
	if vault == nil {
		f := s.app.sealedFace()

		return f.Name, f.Fingerprint
	}

	s.app.rememberFace(vault)

	return vault.InstanceName(), vault.Identity().Fingerprint()
}

// Status is answerable in every state, because being told what state an
// instance is in is what a person reaching it over SSH needs first.
func (s *controlService) Status(
	ctx context.Context, req *connect.Request[ladulasv1.StatusRequest],
) (*connect.Response[ladulasv1.StatusResponse], error) {
	state, since, reason := s.app.StateDetail()

	resp := &ladulasv1.StatusResponse{
		LockState:    state,
		StateSince:   timestamppb.New(since),
		StateReason:  reason,
		UnlockPrompt: s.app.UnsealPrompt(),
		// Answerable in every state, sealed included: where the files are is
		// the first thing somebody asks of an instance that is not working.
		Locations: &ladulasv1.InstanceLocations{
			Store:         s.app.Config.StorePath(),
			Policy:        s.app.Config.PolicyPath(),
			AuditLog:      s.app.Config.AuditPath(),
			AgentSocket:   s.app.Config.SocketPath,
			ControlSocket: s.app.Config.ControlSocket,
		},
	}

	// Counted in every state; a sealed instance's answer is zero, and it is
	// zero because the seal dropped them (decision AU).
	resp.LocalKeys = int32(len(s.app.Parked.List())) //nolint:gosec // capped at DefaultLocalKeyLimit

	// The children are answerable sealed too: a sync process waiting for
	// the unlock is exactly what a sealed box should say it has.
	resp.Children = s.app.ChildStatus()

	// Away while sealed too: nothing answers then, a person or a rule.
	resp.Away = true
	if engine := s.app.Engine(); engine != nil {
		resp.Away = engine.Away()
	}

	vault := s.app.Vault()
	if vault == nil {
		// The instance name and the identity key are both inside the store;
		// a sealed instance says them from the face written beside it the
		// last time it was open (face.go), which is display and nothing
		// else.
		resp.PassphraseWrapping, _ = s.wrapping()
		resp.InstanceName, resp.Fingerprint = s.identity()

		return connect.NewResponse(resp), nil
	}

	resp.InstanceName, resp.Fingerprint = s.identity()
	resp.PassphraseWrapping, resp.KeyringEnrolled = s.wrapping()
	resp.Keys = int32(len(vault.Keys())) //nolint:gosec // a key set that overflows an int32 is not a key set

	grants, err := vault.Grants()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	resp.Grants = int32(len(grants)) //nolint:gosec // likewise

	// A key a peer handed over is waiting for a person, and on a headless box
	// reached over SSH this line is the only thing that will ever mention it
	// (decision S).
	resp.KeyOffers = int32(len(vault.PendingKeyOffers())) //nolint:gosec // the list is capped at eight

	node := s.app.Peer()
	if node == nil {
		return connect.NewResponse(resp), nil
	}

	fromNode, err := node.Status(ctx, req)
	if err != nil {
		return nil, err
	}

	resp.ListenAddresses = fromNode.Msg.GetListenAddresses()
	resp.Peers = fromNode.Msg.GetPeers()
	// The listening side's half of the tunnel (decision AY).
	resp.InboundTunnels = fromNode.Msg.GetInboundTunnels()
	// The keys on other machines, including the machines that are not there
	// (decision N). It is the answer `ladulas keys list` is really after on a
	// keyless box, and the reason it is here rather than derived from the peer
	// rows is that a peer with no link has no rows to derive it from.
	resp.BorrowedKeys = fromNode.Msg.GetBorrowedKeys()

	// A pairing waiting for an answer is something somebody has to do something
	// about, and nothing else on this instance will ever remind them (§7).
	resp.PendingPairings = int32(len(node.PendingPairings())) //nolint:gosec // the pending set is bounded at sixteen

	return connect.NewResponse(resp), nil
}

// Initialize creates the store on an instance that has none, and is the only
// way one is ever created (§14).
//
// The passphrase travels the same road Unlock's does and is wiped the same way.
// What is different is what happens afterwards: the process that made the store
// is the process that owns it, so the instance is unlocked and fully serving
// when this returns, with no restart between creating a store and using it.
func (s *controlService) Initialize(
	_ context.Context, req *connect.Request[ladulasv1.InitializeRequest],
) (*connect.Response[ladulasv1.InitializeResponse], error) {
	message, err := s.app.Initialise(
		req.Msg.GetInstanceName(), req.Msg.GetPassphrase())

	keystore.Wipe(req.Msg.GetPassphrase())

	if errors.Is(err, keystore.ErrExists) {
		return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf(
			"this instance already has a store in %s", s.app.Config.DataDir))
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(&ladulasv1.InitializeResponse{
		InstanceName: vault.InstanceName(),
		Fingerprint:  vault.Identity().Fingerprint(),
		State:        s.app.State(),
		StorePath:    s.app.Config.StorePath(),
		PolicyPath:   s.app.Config.PolicyPath(),
		Message:      message,
	}), nil
}

// Unlock is the other call a sealed instance answers.
//
// The passphrase arrived over a socket only this uid can open, which §14 says
// is the whole gate. What this side owes it is not to keep it: the bytes are
// wiped once the key encryption key has been derived from them.
func (s *controlService) Unlock(
	_ context.Context, req *connect.Request[ladulasv1.UnlockRequest],
) (*connect.Response[ladulasv1.UnlockResponse], error) {
	message, err := s.app.Unlock(req.Msg.GetPassphrase())

	// The request message holds the same bytes the app just wiped, and connect
	// keeps it alive until this handler returns.
	keystore.Wipe(req.Msg.GetPassphrase())

	switch {
	case errors.Is(err, ErrNotInitialised):
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	case errors.Is(err, keystore.ErrPassphraseNeeded):
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	case err != nil:
		return nil, connect.NewError(connect.CodePermissionDenied,
			fmt.Errorf("unlock: %w", err))
	}

	return connect.NewResponse(&ladulasv1.UnlockResponse{
		State:   s.app.State(),
		Message: message,
	}), nil
}

// Lock suspends local approval authority, or seals.
func (s *controlService) Lock(
	_ context.Context, req *connect.Request[ladulasv1.LockRequest],
) (*connect.Response[ladulasv1.LockResponse], error) {
	err := s.app.Lock(req.Msg.GetSeal(), "asked for at the command line")
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	return connect.NewResponse(&ladulasv1.LockResponse{
		State: s.app.State(),
	}), nil
}

// AwaitState holds the call open until the store is in a state the caller is
// waiting for.
//
// The whole of it is a long poll, and the reasons it is one rather than
// something to poll are §14's: the daemon knows the moment the state changes,
// and anything else would find out by asking repeatedly and being told "no" —
// which on a machine somebody is not sitting at is a log full of nothing.
//
// A timeout that runs out is an ordinary answer with reached=false. A caller
// that hangs up is a context that is cancelled, which is the same thing without
// anybody to tell.
func (s *controlService) AwaitState(
	ctx context.Context, req *connect.Request[ladulasv1.AwaitStateRequest],
) (*connect.Response[ladulasv1.AwaitStateResponse], error) {
	want := map[ladulasv1.LockState]bool{}

	for _, state := range req.Msg.GetStates() {
		want[state] = true
	}

	if len(want) == 0 {
		// Unlocked is the only state in which everything works, so it is what
		// somebody who did not say means.
		want[ladulasv1.LockState_LOCK_STATE_UNLOCKED] = true
	}

	if timeout := req.Msg.GetTimeout().AsDuration(); timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	state, reached := s.app.AwaitState(ctx, want)

	_, since, reason := s.app.StateDetail()

	return connect.NewResponse(&ladulasv1.AwaitStateResponse{
		State:       state,
		Reached:     reached,
		StateSince:  timestamppb.New(since),
		StateReason: reason,
	}), nil
}

// The keyring verbs are the daemon's, for the same reason unlocking is: what
// enrolment copies into the platform keychain is the data encryption key, and
// the daemon is the process holding it (decision I, §14).

func (s *controlService) KeyringStatus(
	_ context.Context, _ *connect.Request[ladulasv1.KeyringStatusRequest],
) (*connect.Response[ladulasv1.KeyringStatusResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(&ladulasv1.KeyringStatusResponse{
		Enrolled:           vault.KeyringEnrolled(),
		PassphraseWrapping: vault.HasPassphraseWrapping(),
	}), nil
}

func (s *controlService) SetUnlockAtLogin(
	_ context.Context, req *connect.Request[ladulasv1.SetUnlockAtLoginRequest],
) (*connect.Response[ladulasv1.SetUnlockAtLoginResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	if err := s.app.UnlockAtLogin(req.Msg.GetEnrol()); err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	// The lock topic says whether the gate offers the keychain, and the
	// settings topic draws the switch.
	s.app.touch(ladulasv1.ObserveTopic_OBSERVE_TOPIC_LOCK, ladulasv1.ObserveTopic_OBSERVE_TOPIC_SETTINGS)

	return connect.NewResponse(&ladulasv1.SetUnlockAtLoginResponse{
		Enrolled: vault.KeyringEnrolled(),
	}), nil
}

// PeerListen answers in every state, because "nothing is bound" is what
// somebody is looking at when they ask, and the reason differs (§14).
func (s *controlService) PeerListen(
	_ context.Context, _ *connect.Request[ladulasv1.PeerListenRequest],
) (*connect.Response[ladulasv1.PeerListenResponse], error) {
	return connect.NewResponse(&ladulasv1.PeerListenResponse{
		State: s.app.PeerListenState(),
	}), nil
}

// SetPeerListen needs the store, because that is where the setting goes. A
// sealed instance is told to unseal rather than being given somewhere to write
// it that the next unseal would not read.
func (s *controlService) SetPeerListen(
	_ context.Context, req *connect.Request[ladulasv1.SetPeerListenRequest],
) (*connect.Response[ladulasv1.SetPeerListenResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	detail, err := s.app.SetPeerListen(
		req.Msg.GetSpec(), req.Msg.GetAllowPublic(), req.Msg.GetClear())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	return connect.NewResponse(&ladulasv1.SetPeerListenResponse{
		State:  s.app.PeerListenState(),
		Detail: detail,
	}), nil
}

// Tunnel answers in every state, with what a sealed instance can say: whether
// the build carries tailcat at all (decision AX).
func (s *controlService) Tunnel(
	_ context.Context, _ *connect.Request[ladulasv1.TunnelRequest],
) (*connect.Response[ladulasv1.TunnelResponse], error) {
	return connect.NewResponse(&ladulasv1.TunnelResponse{
		State: s.app.TunnelState(),
	}), nil
}

// SetTunnel needs the store, which is where the setting and the keys go.
func (s *controlService) SetTunnel(
	_ context.Context, req *connect.Request[ladulasv1.SetTunnelRequest],
) (*connect.Response[ladulasv1.TunnelResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	state, err := s.app.SetTunnel(req.Msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	return connect.NewResponse(&ladulasv1.TunnelResponse{State: state}), nil
}

// The grants live in the store, so listing and revoking them are the daemon's
// too. They were the last verbs still opening the store behind a running
// instance, which on a box with no terminal meant they simply did not work.

func (s *controlService) ListGrants(
	_ context.Context, _ *connect.Request[ladulasv1.ListGrantsRequest],
) (*connect.Response[ladulasv1.ListGrantsResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	grants, err := vault.Grants()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return connect.NewResponse(&ladulasv1.ListGrantsResponse{
		Grants: grants,
		Ended:  vault.EndedGrants(),
	}), nil
}

// ExtendGrant puts more time on a promise that is still running.
//
// The order is the same as revoking's and for the same reason: the machine
// holding a delegation is told first, and only then is the record here amended.
// The two failures are opposite in shape and both matter — an undelivered
// revocation leaves somebody signing who should have stopped, and an
// undelivered extension would leave this list promising more than the machine
// acting on it will do.
func (s *controlService) ExtendGrant(
	ctx context.Context, req *connect.Request[ladulasv1.ExtendGrantRequest],
) (*connect.Response[ladulasv1.ExtendGrantResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	grant, err := s.app.Engine().ExtendGrant(
		ctx, req.Msg.GetGrantId(), req.Msg.GetExtendBy().AsDuration())

	switch {
	case errors.Is(err, approval.ErrNoSuchGrant):
		return nil, connect.NewError(connect.CodeNotFound, err)
	case err != nil:
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	s.app.LogLifecycle("grant " + grant.GetGrantId() + " extended: " +
		grant.GetDescription())

	return connect.NewResponse(&ladulasv1.ExtendGrantResponse{
		Grant: grant,
	}), nil
}

// ListDelegations is the other half of ListGrants: the promises somebody else
// made about this instance, which it applies itself (decision P).
//
// They are read from the store rather than from the engine because that is
// where they live, and the count beside each is what it has actually done under
// it — a promise that never says what it covered is a promise nobody here can
// audit (§9), and until this verb existed a machine could self-approve for an
// hour with nothing local that even named the permission it was using.
func (s *controlService) ListDelegations(
	_ context.Context, _ *connect.Request[ladulasv1.ListDelegationsRequest],
) (*connect.Response[ladulasv1.ListDelegationsResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	held, err := vault.Delegations()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	out := make([]*ladulasv1.HeldDelegationInfo, 0, len(held))

	for _, item := range held {
		out = append(out, &ladulasv1.HeldDelegationInfo{
			Delegation:     item.GetDelegation(),
			ReceivedAt:     item.GetReceivedAt(),
			UseCount:       item.GetUseCount(),
			UnreportedUses: uint32(len(item.GetUnreportedUses())), //nolint:gosec // a ledger of unsent reports is not that long
		})
	}

	return connect.NewResponse(&ladulasv1.ListDelegationsResponse{
		Delegations: out,
	}), nil
}

func (s *controlService) RevokeGrant(
	ctx context.Context, req *connect.Request[ladulasv1.RevokeGrantRequest],
) (*connect.Response[ladulasv1.RevokeGrantResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	id := req.Msg.GetGrantId()

	// The other machine first, and only then the store.
	//
	// A delegated grant is a signed promise somebody else is holding and acting
	// on without asking (decision P), so the local record is the smaller half of
	// it: removing that half stops nothing. If the holder cannot be reached the
	// grant is marked instead of removed — still listed, visibly not finished —
	// because the promise is still being kept over there and a list that dropped
	// it would say the signing had stopped.
	if node := s.app.Peer(); node != nil {
		if _, err := node.RevokeDelegation(ctx, id); err != nil {
			if marked := vault.MarkRevokePending(id, time.Now()); marked != nil {
				return nil, connect.NewError(connect.CodeInternal, marked)
			}

			s.app.LogLifecycle("revoke of grant " + id + " is pending: " +
				err.Error())

			return connect.NewResponse(&ladulasv1.RevokeGrantResponse{
				GrantId: id,
				Pending: true,
				Detail:  err.Error(),
			}), nil
		}
	}

	// Revoking is idempotent in the store, which makes a typo look like a
	// success. Somebody taking a promise back wants to be told they took back
	// the one they meant, which is what RevokeLiveGrant is for.
	if err := vault.RevokeLiveGrant(id); err != nil {
		if errors.Is(err, keystore.ErrNoSuchGrant) {
			return nil, connect.NewError(connect.CodeNotFound, err)
		}

		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	s.app.LogLifecycle("revoked grant " + id)

	return connect.NewResponse(&ladulasv1.RevokeGrantResponse{
		GrantId: id,
	}), nil
}

// The key verbs are the daemon's too (§14).
//
// A CLI that opened the store itself to list a key would ask for a passphrase
// on a box whose daemon is already unlocked, and one that wrote to it would be
// rewriting, whole, a document the daemon holds its own whole copy of — nothing
// guards the file against the second writer, so whichever saved last would win.
// Going through the socket also means a generated key is offered by the agent
// the moment it exists, rather than at the next SIGHUP.

func (s *controlService) ListStoredKeys(
	_ context.Context, _ *connect.Request[ladulasv1.ListStoredKeysRequest],
) (*connect.Response[ladulasv1.ListStoredKeysResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	resp := &ladulasv1.ListStoredKeysResponse{}

	for _, key := range vault.Keys() {
		resp.Keys = append(resp.Keys, keystore.KeyInfo(key))
	}

	return connect.NewResponse(resp), nil
}

func (s *controlService) GenerateKey(
	_ context.Context, req *connect.Request[ladulasv1.GenerateKeyRequest],
) (*connect.Response[ladulasv1.GenerateKeyResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	key, err := vault.GenerateKey(req.Msg.GetLabel(), req.Msg.GetComment())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	s.app.LogLifecycle("generated key " + key.GetFingerprint())

	return connect.NewResponse(&ladulasv1.GenerateKeyResponse{
		Key: keystore.KeyInfo(key),
	}), nil
}

// ImportKey answers a passphrase-protected key file with a request for the
// passphrase rather than an error, because the daemon has no terminal to ask on
// and the caller does.
func (s *controlService) ImportKey(
	_ context.Context, req *connect.Request[ladulasv1.ImportKeyRequest],
) (*connect.Response[ladulasv1.ImportKeyResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	// The key and the passphrase that protects it both belong to the caller,
	// and connect keeps the request alive until this returns.
	defer keystore.Wipe(req.Msg.GetPrivateKey())
	defer keystore.Wipe(req.Msg.GetPassphrase())

	key, err := vault.ImportKey(req.Msg.GetPrivateKey(),
		string(req.Msg.GetPassphrase()), req.Msg.GetLabel())

	if errors.Is(err, keystore.ErrPassphraseRequired) {
		return connect.NewResponse(&ladulasv1.ImportKeyResponse{
			PassphraseRequired: true,
		}), nil
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	s.app.LogLifecycle("imported key " + key.GetFingerprint())

	return connect.NewResponse(&ladulasv1.ImportKeyResponse{
		Key: keystore.KeyInfo(key),
	}), nil
}

func (s *controlService) RemoveKey(
	_ context.Context, req *connect.Request[ladulasv1.RemoveKeyRequest],
) (*connect.Response[ladulasv1.RemoveKeyResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	ref := req.Msg.GetKey()

	key, ok := findKey(vault, ref)
	if !ok {
		// A parked key is not in the store and is not removed the way a stored
		// one is (decision AU); saying "no such key" about one the agent is
		// plainly listing would send somebody looking in the wrong place.
		if s.app.Parked.Has(ref) {
			return nil, connect.NewError(connect.CodeFailedPrecondition,
				fmt.Errorf("%q is a key a program parked in the agent, not one "+
					"in the store; `ladulas keys forget` drops it", ref))
		}

		return nil, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("no key %q in the store", ref))
	}

	if err := vault.RemoveKey(ref); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	s.app.LogLifecycle("removed key " + key.GetFingerprint())

	return connect.NewResponse(&ladulasv1.RemoveKeyResponse{
		Fingerprint: key.GetFingerprint(),
	}), nil
}

func (s *controlService) SetKeyEnabled(
	_ context.Context, req *connect.Request[ladulasv1.SetKeyEnabledRequest],
) (*connect.Response[ladulasv1.SetKeyEnabledResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	ref := req.Msg.GetKey()

	if err := vault.SetKeyDisabled(ref, !req.Msg.GetEnabled()); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	key, ok := findKey(vault, ref)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("no key %q in the store", ref))
	}

	return connect.NewResponse(&ladulasv1.SetKeyEnabledResponse{
		Key: keystore.KeyInfo(key),
	}), nil
}

// SetKeyAgentUse takes a key out of the agent's identity list, or puts it back
// (decision T).
//
// It is a weaker thing than disabling the key, and the difference is the whole
// reason it exists: what is switched off here is ssh being handed the key and
// told to try it, not the key. Anything that names the key — `user.signingkey`,
// a peer asking for a signature with it — goes on working.
// A peer that borrows the key is not told; it asks. A requester relearns what a
// holder offers on every heartbeat (§8), which is the same half-minute that
// `peers allow --key` already takes to reach it, and this instance's own agent
// stops offering the key at once because it reads the store per request.
func (s *controlService) SetKeyAgentUse(
	_ context.Context, req *connect.Request[ladulasv1.SetKeyAgentUseRequest],
) (*connect.Response[ladulasv1.SetKeyAgentUseResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	key, err := vault.SetKeyAgentUse(req.Msg.GetKey(), req.Msg.GetAgentUse())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	return connect.NewResponse(&ladulasv1.SetKeyAgentUseResponse{
		Key: keystore.KeyInfo(key),
	}), nil
}

func findKey(
	vault *keystore.Vault, ref string,
) (*storepb.StoredKey, bool) {
	for _, key := range vault.Keys() {
		if key.GetLabel() == ref || key.GetFingerprint() == ref {
			return key, true
		}
	}

	return nil, false
}

func (s *controlService) BeginPairing(
	ctx context.Context,
	req *connect.Request[ladulasv1.BeginPairingRequest],
	stream *connect.ServerStream[ladulasv1.PairingProgress],
) error {
	node, err := s.peerControl()
	if err != nil {
		return err
	}

	return node.BeginPairing(ctx, req, stream)
}

func (s *controlService) PairWithPeer(
	ctx context.Context,
	req *connect.Request[ladulasv1.PairWithPeerRequest],
	stream *connect.ServerStream[ladulasv1.PairingProgress],
) error {
	node, err := s.peerControl()
	if err != nil {
		return err
	}

	if req.Msg.GetNearby() != "" {
		resolved, err := s.resolveNearby(req.Msg)
		if err != nil {
			return err
		}

		req = connect.NewRequest(resolved)
	}

	return node.PairWithPeer(ctx, req, stream)
}

// resolveNearby turns a join that names a listed machine into one that names
// the address the list checked for it (decision AW).
//
// It is resolved here, once, when the join starts: the entry's one address is
// dialled and nothing else is, and a refusal is the end of the attempt. The
// joiner's cap in decision AV is "one PIN exchange per press, never the same
// PIN at another entry or another address", and resolving to a single address
// before anything is dialled is the half of that the list is responsible for.
//
// The code has to be the PIN. A machine found this way was found by name, so
// a typed PIN is all the person has; a full code carries its own key and its
// own addresses and has no use for a list.
func (s *controlService) resolveNearby(
	msg *ladulasv1.PairWithPeerRequest,
) (*ladulasv1.PairWithPeerRequest, error) {
	if msg.GetAddress() != "" {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("name a machine from the list or give an address, not both"))
	}

	pin, err := trust.ParsePIN(msg.GetCode())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("a machine picked from the list takes the six-digit PIN "+
				"it is showing"))
	}

	nearby := s.app.Nearby()
	if nearby == nil {
		return nil, connect.NewError(
			connect.CodeFailedPrecondition, s.app.noStoreError())
	}

	entry, ok := nearby.Resolve(msg.GetNearby())
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound,
			errors.New("that machine is no longer showing a PIN on the "+
				"network; look again"))
	}

	return &ladulasv1.PairWithPeerRequest{
		Address: entry.Address,
		Code:    string(pin),
	}, nil
}

// BrowsePairings lists the machines on the local network showing a pairing
// PIN, for as long as the caller holds the stream (decision AW). The instance
// browses only while somebody does.
//
// It needs the peer channel, not just the store, because a list of machines
// to pair with is no use to an instance that cannot dial one.
func (s *controlService) BrowsePairings(
	ctx context.Context,
	_ *connect.Request[ladulasv1.BrowsePairingsRequest],
	stream *connect.ServerStream[ladulasv1.NearbyPairings],
) error {
	if _, err := s.peerControl(); err != nil {
		return err
	}

	nearby := s.app.Nearby()
	if nearby == nil {
		return connect.NewError(connect.CodeFailedPrecondition, s.app.noStoreError())
	}

	updates, release, err := nearby.Subscribe()
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}

	defer release()

	for {
		if err := stream.Send(nearbyToWire(nearby.List())); err != nil {
			return err
		}

		select {
		case _, open := <-updates:
			if !open {
				return connect.NewError(connect.CodeFailedPrecondition,
					discovery.ErrBrowserClosed)
			}
		case <-ctx.Done():
			return nil
		}
	}
}

func nearbyToWire(entries []discovery.Entry) *ladulasv1.NearbyPairings {
	out := &ladulasv1.NearbyPairings{}

	for _, entry := range entries {
		out.Pairings = append(out.Pairings, &ladulasv1.NearbyPairing{
			Id:        entry.ID,
			Name:      entry.Name,
			Interface: entry.Interface,
			Address:   entry.Address,
			Duplicate: entry.Duplicate,
			SeenAt:    timestamppb.New(entry.SeenAt),
		})
	}

	return out
}

func (s *controlService) AnswerPairing(
	ctx context.Context, req *connect.Request[ladulasv1.AnswerPairingRequest],
) (*connect.Response[ladulasv1.AnswerPairingResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.AnswerPairing(ctx, req)
}

// The pairings verbs are how a pairing that outlived the command that started
// it is answered (§7, §14). Like everything else here they are the daemon's:
// the pending pairings live in the encrypted store, so a sealed instance can
// neither list nor answer one — which is a cost that is stated rather than
// worked around, exactly as it is for the trust records themselves.

func (s *controlService) ListPendingPairings(
	ctx context.Context,
	req *connect.Request[ladulasv1.ListPendingPairingsRequest],
) (*connect.Response[ladulasv1.ListPendingPairingsResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.ListPendingPairings(ctx, req)
}

func (s *controlService) AnswerPendingPairing(
	ctx context.Context,
	req *connect.Request[ladulasv1.AnswerPendingPairingRequest],
) (*connect.Response[ladulasv1.AnswerPendingPairingResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.AnswerPendingPairing(ctx, req)
}

func (s *controlService) WithdrawPairing(
	ctx context.Context, req *connect.Request[ladulasv1.WithdrawPairingRequest],
) (*connect.Response[ladulasv1.WithdrawPairingResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.WithdrawPairing(ctx, req)
}

func (s *controlService) SetPeerDirections(
	ctx context.Context, req *connect.Request[ladulasv1.SetPeerDirectionsRequest],
) (*connect.Response[ladulasv1.SetPeerDirectionsResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.SetPeerDirections(ctx, req)
}

func (s *controlService) RenamePeer(
	ctx context.Context, req *connect.Request[ladulasv1.RenamePeerRequest],
) (*connect.Response[ladulasv1.RenamePeerResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.RenamePeer(ctx, req)
}

func (s *controlService) RevokePeer(
	ctx context.Context, req *connect.Request[ladulasv1.RevokePeerRequest],
) (*connect.Response[ladulasv1.RevokePeerResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.RevokePeer(ctx, req)
}

// Mesh introduces the machines this one is trusted for to each other
// (decision BV). It is a pairing act, so it stays on the socket: the person at
// this machine starts it, never a peer administering it.
func (s *controlService) Mesh(
	ctx context.Context, req *connect.Request[ladulasv1.MeshRequest],
) (*connect.Response[ladulasv1.MeshResponse], error) {
	node, err := s.peerControl()
	if err != nil {
		return nil, err
	}

	return node.Mesh(ctx, req)
}

// The parked keys' verbs (§10, decision AU).
//
// Listing is answerable in every state: a sealed instance holds none, because
// the seal dropped them, and "none" is the answer. Forgetting one is likewise
// stateless. Promotion needs the store open, and could not be otherwise —
// there is nothing parked in a sealed instance to promote.

func (s *controlService) ListLocalKeys(
	_ context.Context, _ *connect.Request[ladulasv1.ListLocalKeysRequest],
) (*connect.Response[ladulasv1.ListLocalKeysResponse], error) {
	return connect.NewResponse(&ladulasv1.ListLocalKeysResponse{
		Keys: s.app.Parked.List(),
	}), nil
}

// ForgetLocalKey drops a parked key. It is a separate verb from RemoveKey on
// purpose: that one deletes an unrecoverable private key out of the store, and
// this drops a cached credential the program will add again. The same word for
// both would put an irreversible action and a trivial one behind one muscle
// memory.
func (s *controlService) ForgetLocalKey(
	_ context.Context, req *connect.Request[ladulasv1.ForgetLocalKeyRequest],
) (*connect.Response[ladulasv1.ForgetLocalKeyResponse], error) {
	dropped, err := s.app.Parked.Forget(req.Msg.GetKey())
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	return connect.NewResponse(&ladulasv1.ForgetLocalKeyResponse{
		Key: dropped[0],
	}), nil
}

// PromoteLocalKey writes a parked key into the store as a portable key.
//
// The store passphrase is re-entered first, as it is before a transfer
// (decision S), and what it gates is the same thing: the store is open, so it
// unlocks nothing, and it exists to make the operator stop. This is the moment
// key material a program chose becomes key material Ladulås will keep,
// encrypt, back up and — once it is portable — be able to hand to a peer. It
// is reversible in a way a transfer is not, `keys remove` undoes it
// completely, and the gate stays anyway: what it protects is the invariant
// that nothing enters the store without a passphrase.
//
// The key is taken out of the parked set only once the passphrase has been
// checked and the label is known to be free, so that a refused promotion
// leaves the parked key exactly where it was.
func (s *controlService) PromoteLocalKey(
	_ context.Context, req *connect.Request[ladulasv1.PromoteLocalKeyRequest],
) (*connect.Response[ladulasv1.PromoteLocalKeyResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	defer keystore.Wipe(req.Msg.GetPassphrase())

	if len(req.Msg.GetPassphrase()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("promoting a key needs the store passphrase"))
	}

	if err := vault.VerifyPassphrase(req.Msg.GetPassphrase()); err != nil {
		return nil, connect.NewError(connect.CodePermissionDenied, err)
	}

	label := req.Msg.GetLabel()
	if label == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("promoting a key needs a label for it in the store"))
	}

	if _, taken := findKey(vault, label); taken {
		return nil, connect.NewError(connect.CodeAlreadyExists,
			fmt.Errorf("the store already has a key called %q", label))
	}

	if !s.app.Parked.Has(req.Msg.GetKey()) {
		return nil, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("%w: %s", agent.ErrNoSuchLocalKey, req.Msg.GetKey()))
	}

	private, taken, err := s.app.Parked.Take(req.Msg.GetKey())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	var (
		comment     string
		certDropped bool
	)

	for _, info := range taken {
		if comment == "" {
			comment = info.GetLabel()
		}

		certDropped = certDropped || info.GetCertificate()
	}

	key, err := vault.AdoptKey(private, comment, label)
	if err != nil {
		// The parked entries are gone and the store refused the key, which is
		// the one outcome that loses something: it is said in the error, and
		// the program that parked the key will park it again.
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("the parked key was dropped but the store refused it: %w", err))
	}

	s.app.LogLifecycle(fmt.Sprintf("adopted parked key %s as %q",
		key.GetFingerprint(), key.GetLabel()))

	return connect.NewResponse(&ladulasv1.PromoteLocalKeyResponse{
		Key:                keystore.KeyInfo(key),
		CertificateDropped: certDropped,
	}), nil
}
