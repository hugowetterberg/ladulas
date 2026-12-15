package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
	"github.com/hugowetterberg/ladulas/pkg/peer"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// Which trusted machine executes for this one, and moving a request between
// them (decision BE).
//
// docat elected an active HPC among the attached ones and moved it with `T`,
// and the move never took: a reconnecting HPC queued behind its own dead
// session, and pressing T left the leader where it was. This replaces the
// election rather than porting it. A trusted machine is its Ladulås identity,
// so a reconnect is the same machine by construction; the order is computed
// per request from what the links know — the pinned machine, then the ones
// somebody is at, then the rest that are up — and a request that has not been
// decided when the pin moves is withdrawn from the old machine and asked of
// the new one, keeping the deadline it started with.

// defaultRemoteTimeout is how long a request to a trusted machine waits for a
// decision when the caller names no timeout: docat's request_timeout.
const defaultRemoteTimeout = 10 * time.Minute

// executionSignal tells waiting requests that the pin moved.
type executionSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (e *executionSignal) wait() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.ch == nil {
		e.ch = make(chan struct{})
	}

	return e.ch
}

func (e *executionSignal) changed() {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.ch != nil {
		close(e.ch)
	}

	e.ch = make(chan struct{})
}

// executingOrder is the trusted machines that are up, best first.
func (a *App) executingOrder() ([]peer.Holder, string) {
	current := a.currentCore()
	if current == nil || current.peer == nil {
		return nil, ""
	}

	pinned := current.vault.ExecutingHolder()
	holders := current.peer.Holders()

	rank := func(h peer.Holder) int {
		switch {
		case !h.Online:
			return 3
		case h.Fingerprint == pinned:
			return 0
		case h.Attended:
			return 1
		default:
			return 2
		}
	}

	slices.SortStableFunc(holders, func(x, y peer.Holder) int {
		return rank(x) - rank(y)
	})

	return holders, pinned
}

// errNoHolder is a request with no trusted machine up to ask.
var errNoHolder = errors.New("no trusted machine is reachable to ask")

// withExecutor runs attempt against the executing machine until it decides,
// moving it when the pin moves before the decision, and trying the next
// machine when one cannot be reached. Every attempt is given what is left of
// the original deadline.
func (a *App) withExecutor(
	ctx context.Context, timeout time.Duration,
	attempt func(ctx context.Context, holder peer.Holder, remaining time.Duration, decided func()) error,
) error {
	if timeout <= 0 {
		timeout = defaultRemoteTimeout
	}

	deadline := time.Now().Add(timeout)
	skip := map[string]bool{}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return connect.NewError(connect.CodeDeadlineExceeded,
				errors.New("no trusted machine decided before the deadline"))
		}

		moved := a.execution.wait()

		var holder *peer.Holder

		order, _ := a.executingOrder()
		for i := range order {
			if order[i].Online && !skip[order[i].Fingerprint] {
				holder = &order[i]

				break
			}
		}

		if holder == nil {
			// Nobody is up, or everybody up has just failed. Wait for the pin
			// to move or a second to pass, as docat held a run until an HPC
			// attached; the deadline bounds it.
			clear(skip)

			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-moved:
			case <-time.After(min(time.Second, remaining)):
				if len(order) == 0 {
					return connect.NewError(connect.CodeFailedPrecondition, errNoHolder)
				}
			}

			continue
		}

		var (
			wasDecided atomic.Bool
			wasMoved   atomic.Bool
		)

		attemptCtx, cancel := context.WithDeadline(ctx, deadline)

		go func() {
			select {
			case <-moved:
				if !wasDecided.Load() {
					wasMoved.Store(true)
					cancel()
				}
			case <-attemptCtx.Done():
			}
		}()

		err := attempt(attemptCtx, *holder, remaining, func() { wasDecided.Store(true) })

		cancel()

		switch {
		case wasDecided.Load():
			return err
		case wasMoved.Load():
			a.log.Info("the executing machine moved; asking the new one",
				"from", holder.Name)

			clear(skip)

			continue
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		}

		a.log.Warn("a trusted machine could not be asked; trying the next",
			"holder", holder.Name, "error", err.Error())

		skip[holder.Fingerprint] = true
	}
}

// resolvesOnHolder is where this instance resolves env files.
//
// Automatically (decision BF, amended 2026-12-14): an instance with secrets
// or env-file configuration of its own resolves here, because those are the
// credentials to resolve with. One with neither resolves on a holder that is
// up, whatever else it is paired with, because it has nothing to resolve
// with itself. Only with no holder up does the tier decide, read from the
// pairings: an agent machine asks anyway, and the failure says no trusted
// machine is up; any other machine tries here.
//
// The middle clause is the amendment. It used to be the tier alone, so a
// machine with no credentials that also approved for an agent machine, or
// was paired both ways with a phone, counted as trusted and resolved
// itself: Horatio did, and every vault:// reference timed out against a
// Vault it has no route to.
func (a *App) resolvesOnHolder() bool {
	switch a.Config.ResolveOn {
	case "here":
		return false
	case "holder":
		return true
	}

	current := a.currentCore()
	if current == nil || current.peer == nil {
		return false
	}

	_, err := os.Stat(a.Config.SecretsConfigDir())
	ownsCredentials := len(current.vault.SecretNames("")) > 0 || err == nil

	order, _ := a.executingOrder()
	holderUp := slices.ContainsFunc(order, func(h peer.Holder) bool { return h.Online })

	return resolveOnHolder(ownsCredentials, holderUp, isAgentMachine(current.vault.Peers()))
}

// resolveOnHolder is the automatic rule of resolvesOnHolder, on its facts.
func resolveOnHolder(ownsCredentials, holderUp, agentMachine bool) bool {
	switch {
	case ownsCredentials:
		return false
	case holderUp:
		return true
	default:
		return agentMachine
	}
}

// isAgentMachine reads this instance's tier from its pairings.
func isAgentMachine(records []*storepb.TrustRecord) bool {
	agent := false

	for _, record := range records {
		switch trust.RecordTier(record) {
		case trust.TierThisAgent:
			agent = true
		case trust.TierTrusted, trust.TierPeerAgent:
			return false
		case trust.TierUnspecified:
		}
	}

	return agent
}

// isTrustedMachine reads whether this instance is a trusted machine from its
// pairings, for sync's owners of rules (decision BM), where the safe answer
// is the opposite of isAgentMachine's. An instance is trusted when it is
// the trusted side of a pairing made with a tier and the agent side of
// none. One with no pairings, or only pairings older than tiers, cannot
// tell, and is not trusted: the CLI there counts as the agent, and a person
// protects its rules from the app.
func isTrustedMachine(records []*storepb.TrustRecord) bool {
	trusted := false

	for _, record := range records {
		if trust.RecordTier(record) == trust.TierThisAgent {
			return false
		}

		switch trust.TierFromWire(record.GetTier()) {
		case trust.TierTrusted, trust.TierPeerAgent:
			trusted = true
		case trust.TierThisAgent, trust.TierUnspecified:
		}
	}

	return trusted
}

// remoteResolve asks the executing machine to resolve an env file.
func (a *App) remoteResolve(
	ctx context.Context, req *ladulasv1.ResolveEnvRequest,
) (*ladulasv1.ResolveEnvResponse, error) {
	node := a.Peer()
	if node == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errNoHolder)
	}

	var out *ladulasv1.ResolveEnvResponse

	err := a.withExecutor(ctx, req.GetTimeout().AsDuration(),
		func(ctx context.Context, holder peer.Holder, remaining time.Duration, decided func()) error {
			asked := proto.CloneOf(req)
			asked.Timeout = durationpb.New(remaining)

			resp, err := node.ResolveOn(ctx, holder.Fingerprint, asked)
			if err != nil {
				return err
			}

			// A cancellation is the move this side made, not an answer.
			if ctx.Err() != nil {
				return ctx.Err()
			}

			decided()

			out = resp

			return nil
		})

	return out, err
}

// RemoteExec runs a published command on the executing trusted machine.
func (s *controlService) RemoteExec(
	ctx context.Context, req *connect.Request[ladulasv1.ExecRequest],
	stream *connect.ServerStream[ladulasv1.ExecResponse],
) error {
	if _, err := s.vault(); err != nil {
		return err
	}

	node := s.app.Peer()
	if node == nil {
		return connect.NewError(connect.CodeFailedPrecondition, errNoHolder)
	}

	return s.app.withExecutor(ctx, req.Msg.GetTimeout().AsDuration(),
		func(ctx context.Context, holder peer.Holder, remaining time.Duration, decided func()) error {
			asked := proto.CloneOf(req.Msg)
			asked.Timeout = durationpb.New(remaining)

			return node.ExecOn(ctx, holder.Fingerprint, asked, func(ev *ladulasv1.ExecResponse) error {
				// Anything arriving after the move is the old machine
				// withdrawing, and is not this request's answer.
				if ctx.Err() != nil {
					return ctx.Err()
				}

				if d := ev.GetDecision(); d != nil {
					decided()

					if d.GetExecutor() == "" {
						d.Executor = holder.Name
					}
				}

				return stream.Send(ev)
			})
		})
}

// ExecutingHolders reports the order a request would try.
func (s *controlService) ExecutingHolders(
	_ context.Context, _ *connect.Request[ladulasv1.ExecutingHoldersRequest],
) (*connect.Response[ladulasv1.ExecutingHoldersResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	return connect.NewResponse(s.app.executingHolders()), nil
}

func (a *App) executingHolders() *ladulasv1.ExecutingHoldersResponse {
	order, pinned := a.executingOrder()

	out := &ladulasv1.ExecutingHoldersResponse{Pinned: pinned}

	for _, h := range order {
		out.Holders = append(out.Holders, &ladulasv1.ExecutingHolder{
			Name:        h.Name,
			Fingerprint: h.Fingerprint,
			Online:      h.Online,
			Attended:    h.Attended,
		})
	}

	return out
}

// PinExecutingHolder pins a trusted machine by name or fingerprint.
func (s *controlService) PinExecutingHolder(
	_ context.Context, req *connect.Request[ladulasv1.PinExecutingHolderRequest],
) (*connect.Response[ladulasv1.ExecutingHoldersResponse], error) {
	vault, err := s.vault()
	if err != nil {
		return nil, err
	}

	fingerprint := ""

	if want := req.Msg.GetHolder(); want != "" {
		order, _ := s.app.executingOrder()

		for _, h := range order {
			if h.Fingerprint == want || h.Name == want {
				fingerprint = h.Fingerprint
			}
		}

		if fingerprint == "" {
			return nil, connect.NewError(connect.CodeNotFound,
				fmt.Errorf("%q is not a machine that approves for this one", want))
		}
	}

	if err := s.app.pinExecutor(vault, fingerprint); err != nil {
		return nil, err
	}

	return connect.NewResponse(s.app.executingHolders()), nil
}

func (a *App) pinExecutor(vault *keystore.Vault, fingerprint string) error {
	if err := vault.SetExecutingHolder(fingerprint); err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}

	a.execution.changed()

	if fingerprint == "" {
		a.lifecycle("the executing machine is chosen by presence")
	} else {
		a.lifecycle("the executing machine is pinned to " + fingerprint)
	}

	return nil
}

// TakeExecution tells every machine that may ask this one that this one
// executes for it now.
func (s *controlService) TakeExecution(
	ctx context.Context, req *connect.Request[ladulasv1.TakeExecutionRequest],
) (*connect.Response[ladulasv1.TakeExecutionResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	node := s.app.Peer()
	if node == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			errors.New("the peer channel is off"))
	}

	out := &ladulasv1.TakeExecutionResponse{}

	for _, record := range node.Requesters() {
		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := node.ClaimOn(callCtx, record.GetFingerprint(), req.Msg.GetClaim())

		cancel()

		if err != nil {
			out.Unreachable = append(out.Unreachable, record.GetName())

			continue
		}

		out.Told = append(out.Told, record.GetName())
	}

	return connect.NewResponse(out), nil
}

// credentialsHandler is the peer node's view of this instance's credentials.
type credentialsHandler struct {
	app   *App
	vault *keystore.Vault
}

var _ peer.Credentials = credentialsHandler{}

// Exec hands an agent machine's exec to the broker, which asks this
// instance's engine before it runs anything.
//
// The broker is reached over its channel (decision BO): a broker that is
// not running is an exec that cannot be served here, said to the agent machine
// as such, and it moves on to the next trusted machine.
func (c credentialsHandler) Exec(
	ctx context.Context, _ *storepb.TrustRecord, req *ladulasv1.ExecRequest,
	send func(*ladulasv1.ExecResponse) error,
) error {
	stream, err := c.app.brokerClient().Exec(ctx, connect.NewRequest(req))
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, fmt.Errorf("reach the broker: %w", err))
	}

	defer func() { _ = stream.Close() }()

	for stream.Receive() {
		if err := send(stream.Msg()); err != nil {
			return err
		}
	}

	if err := stream.Err(); err != nil {
		return connect.NewError(connect.CodeUnavailable, fmt.Errorf("the broker: %w", err))
	}

	return nil
}

// ResolveEnv resolves for an agent machine, named on the request from what
// the channel proved.
func (c credentialsHandler) ResolveEnv(
	ctx context.Context, from *storepb.TrustRecord, req *ladulasv1.ResolveEnvRequest,
) (*ladulasv1.ResolveEnvResponse, error) {
	// A reveal prints values for a person, which is a trusted machine's to
	// ask for (decision CB). An agent machine's word that it is running
	// something is all a holder has to go on for a resolution; it does not
	// get to ask for the values as such.
	if req.GetReveal() && trust.RecordTier(from) != trust.TierTrusted {
		return nil, connect.NewError(connect.CodePermissionDenied, errRevealOnAgent)
	}

	return c.app.resolveEnv(ctx, req, nil)
}

// errRevealOnAgent is a reveal asked for by, or on, an agent machine.
var errRevealOnAgent = errors.New("printing a secret is for a trusted machine: " +
	"an agent machine has secrets resolved only for a command it runs, " +
	"with ttrun or ladulas run")

// isAgentMachine reports whether this instance is an agent machine by its
// pairings.
func (a *App) isAgentMachine() bool {
	current := a.currentCore()
	if current == nil {
		return false
	}

	return isAgentMachine(current.vault.Peers())
}

// ClaimExecution pins the claiming machine, or unpins it when it hands the
// choice back.
func (c credentialsHandler) ClaimExecution(
	_ context.Context, from *storepb.TrustRecord, claim bool,
) error {
	switch {
	case claim:
		return c.app.pinExecutor(c.vault, from.GetFingerprint())
	case c.vault.ExecutingHolder() == from.GetFingerprint():
		return c.app.pinExecutor(c.vault, "")
	default:
		return nil
	}
}

var _ peer.PublishedLister = credentialsHandler{}

// PublishedCommands answers an agent machine asking what this one publishes,
// from the broker: the names it would run, and nothing of how.
func (c credentialsHandler) PublishedCommands(
	ctx context.Context,
) (*ladulasv1.PublishedCommandsResponse, error) {
	resp, err := c.app.brokerClient().PublishedCommands(ctx,
		connect.NewRequest(&ladulasv1.PublishedCommandsRequest{}))
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, fmt.Errorf("reach the broker: %w", err))
	}

	return resp.Msg, nil
}

// RemotePublishedCommands asks a trusted machine what it publishes: the one
// named, or the first up in the order an exec would try. It is how an agent
// machine, which publishes nothing, can say what it could ask for.
func (s *controlService) RemotePublishedCommands(
	ctx context.Context, req *connect.Request[ladulasv1.RemotePublishedCommandsRequest],
) (*connect.Response[ladulasv1.PublishedCommandsResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	node := s.app.Peer()
	if node == nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errNoHolder)
	}

	order, _ := s.app.executingOrder()
	want := req.Msg.GetHolder()

	var holder *peer.Holder

	for i := range order {
		h := order[i]

		if want != "" && h.Name != want && h.Fingerprint != want {
			continue
		}

		if want == "" && !h.Online {
			continue
		}

		holder = &h

		break
	}

	if holder == nil {
		if want != "" {
			return nil, connect.NewError(connect.CodeNotFound,
				fmt.Errorf("%s is not a trusted machine that executes for this one", want))
		}

		return nil, connect.NewError(connect.CodeFailedPrecondition, errNoHolder)
	}

	resp, err := node.PublishedOn(ctx, holder.Fingerprint)
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}

	return connect.NewResponse(resp), nil
}
