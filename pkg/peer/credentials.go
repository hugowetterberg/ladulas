package peer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"

	"connectrpc.com/connect"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1/ladulasv1connect"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// The credential calls between an agent machine and a trusted machine
// (decision BE). The node carries them and authorizes them; what they do is
// the embedder's, through Credentials, because running a command and reading
// an env file are a desktop's business and nothing a phone's core links.

// maxCredentialBytes bounds a credential request: an env file, or an exec with
// the broker's 1 MiB of standard input and room for its arguments.
const maxCredentialBytes = 2 << 20

// Credentials is what a node hands the credential calls to.
type Credentials interface {
	// Exec runs a published command for the peer from, sending the decision,
	// the output and the exit as they happen.
	Exec(ctx context.Context, from *storepb.TrustRecord, req *ladulasv1.ExecRequest,
		send func(*ladulasv1.ExecResponse) error) error
	// ResolveEnv resolves an env file for a command the peer from will run.
	ResolveEnv(ctx context.Context, from *storepb.TrustRecord,
		req *ladulasv1.ResolveEnvRequest) (*ladulasv1.ResolveEnvResponse, error)
	// ClaimExecution is the peer from, a machine that approves for this one,
	// claiming execution — or with claim false handing it back.
	ClaimExecution(ctx context.Context, from *storepb.TrustRecord, claim bool) error
}

// asked names the agent machine on a request from what the channel proved,
// replacing whatever the request said: the machine asking does not get to
// name itself on the card.
func asked(from *storepb.TrustRecord, agent *ladulasv1.AgentContext) *ladulasv1.AgentContext {
	out := &ladulasv1.AgentContext{Machine: from.GetName(), Client: "ladulas"}

	if agent != nil {
		out.Session = agent.GetSession()

		if agent.GetClient() != "" {
			out.Client = agent.GetClient()
		}
	}

	return out
}

// Exec is the trusted machine's side of an agent machine's exec.
func (s *peerService) Exec(
	ctx context.Context, req *connect.Request[ladulasv1.ExecRequest],
	stream *connect.ServerStream[ladulasv1.ExecResponse],
) error {
	_, record, err := s.node.authorize(ctx)
	if err != nil {
		return err
	}

	if s.node.credentials == nil {
		return connect.NewError(connect.CodeUnimplemented,
			errors.New("this instance runs nothing for other machines"))
	}

	msg := req.Msg
	msg.Agent = asked(record, msg.GetAgent())

	return s.node.credentials.Exec(ctx, record, msg, stream.Send)
}

// ResolveEnv is the trusted machine's side of an agent machine's run.
func (s *peerService) ResolveEnv(
	ctx context.Context, req *connect.Request[ladulasv1.ResolveEnvRequest],
) (*connect.Response[ladulasv1.ResolveEnvResponse], error) {
	_, record, err := s.node.authorize(ctx)
	if err != nil {
		return nil, err
	}

	if s.node.credentials == nil {
		return nil, connect.NewError(connect.CodeUnimplemented,
			errors.New("this instance resolves nothing for other machines"))
	}

	msg := req.Msg
	msg.Agent = asked(record, msg.GetAgent())

	resp, err := s.node.credentials.ResolveEnv(ctx, record, msg)
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(resp), nil
}

// ClaimExecution is the agent machine's side of a trusted machine taking over.
func (s *peerService) ClaimExecution(
	ctx context.Context, req *connect.Request[ladulasv1.ClaimExecutionRequest],
) (*connect.Response[ladulasv1.ClaimExecutionResponse], error) {
	_, record, err := s.node.approverFor(ctx)
	if err != nil {
		return nil, err
	}

	if s.node.credentials == nil {
		return nil, connect.NewError(connect.CodeUnimplemented,
			errors.New("this instance asks nobody to execute"))
	}

	if err := s.node.credentials.ClaimExecution(ctx, record, req.Msg.GetClaim()); err != nil {
		return nil, err
	}

	return connect.NewResponse(&ladulasv1.ClaimExecutionResponse{}), nil
}

// Holder is a trusted machine as executing-holder selection sees it.
type Holder struct {
	Name        string
	Fingerprint string
	Online      bool
	// Attended is the machine's word, on its last presence beat, that
	// somebody is at it.
	Attended bool
}

// Holders lists the machines that approve for this one, sorted by name, with
// what the links know of them.
func (n *Node) Holders() []Holder {
	var out []Holder

	for _, record := range n.trust.Peers() {
		if !record.GetMayApprove() {
			continue
		}

		h := Holder{Name: record.GetName(), Fingerprint: record.GetFingerprint()}

		if l := n.link(record.GetFingerprint()); l != nil {
			l.mu.Lock()
			h.Online = l.online
			h.Attended = l.online && l.attended
			l.mu.Unlock()
		}

		out = append(out, h)
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})

	return out
}

// Requesters lists the machines that may ask this one.
func (n *Node) Requesters() []*storepb.TrustRecord {
	var out []*storepb.TrustRecord

	for _, record := range n.trust.Peers() {
		if record.GetMayRequest() {
			out = append(out, record)
		}
	}

	return out
}

func (n *Node) peerRecord(fingerprint string) (*storepb.TrustRecord, error) {
	record, ok := n.trust.Peer(fingerprint)
	if !ok {
		return nil, fmt.Errorf("%s is not a paired peer", fingerprint)
	}

	return record, nil
}

// ErrStarted wraps an error that ended an exec after the holder had started
// answering it. Such a request is not moved to another holder: it was
// decided, and may have run.
var ErrStarted = errors.New("the holder had started answering")

// ExecOn runs a published command on the trusted machine with the given
// fingerprint, handing each event to recv as it arrives.
//
// The paths to the machine are tried in turn only until one of them has said
// anything; after that a failure is the request's, wrapped in ErrStarted, and
// nothing is tried again — a second path would be a second run.
func (n *Node) ExecOn(
	ctx context.Context, fingerprint string, req *ladulasv1.ExecRequest,
	recv func(*ladulasv1.ExecResponse) error,
) error {
	record, err := n.peerRecord(fingerprint)
	if err != nil {
		return err
	}

	var after error

	err = n.call(ctx, record, func(ctx context.Context, client *http.Client, baseURL string) error {
		stream, err := ladulasv1connect.NewCredentialServiceClient(client, baseURL,
			connect.WithSendMaxBytes(maxCredentialBytes)).Exec(ctx, connect.NewRequest(req))
		if err != nil {
			return fmt.Errorf("ask %s to run %s: %w", record.GetName(), req.GetCommand(), err)
		}

		defer func() { _ = stream.Close() }()

		started := false

		for stream.Receive() {
			started = true

			if err := recv(stream.Msg()); err != nil {
				after = fmt.Errorf("%w: %w", ErrStarted, err)

				return nil
			}
		}

		if err := stream.Err(); err != nil {
			if started {
				after = fmt.Errorf("%w: %w", ErrStarted, err)

				return nil
			}

			return fmt.Errorf("ask %s to run %s: %w", record.GetName(), req.GetCommand(), err)
		}

		if !started {
			return fmt.Errorf("%s ended the run without a word", record.GetName())
		}

		return nil
	})
	if err != nil {
		return err
	}

	return after
}

// ResolveOn asks the trusted machine with the given fingerprint to resolve an
// env file.
func (n *Node) ResolveOn(
	ctx context.Context, fingerprint string, req *ladulasv1.ResolveEnvRequest,
) (*ladulasv1.ResolveEnvResponse, error) {
	record, err := n.peerRecord(fingerprint)
	if err != nil {
		return nil, err
	}

	var out *ladulasv1.ResolveEnvResponse

	err = n.call(ctx, record, func(ctx context.Context, client *http.Client, baseURL string) error {
		resp, err := ladulasv1connect.NewCredentialServiceClient(client, baseURL,
			connect.WithSendMaxBytes(maxCredentialBytes)).ResolveEnv(ctx, connect.NewRequest(req))
		if err != nil {
			return fmt.Errorf("ask %s to resolve: %w", record.GetName(), err)
		}

		out = resp.Msg

		return nil
	})

	return out, err
}

// ClaimOn tells the agent machine with the given fingerprint that this one
// executes for it from now on, or with claim false that presence decides
// again.
func (n *Node) ClaimOn(ctx context.Context, fingerprint string, claim bool) error {
	record, err := n.peerRecord(fingerprint)
	if err != nil {
		return err
	}

	return n.call(ctx, record, func(ctx context.Context, client *http.Client, baseURL string) error {
		_, err := ladulasv1connect.NewCredentialServiceClient(client, baseURL).ClaimExecution(ctx,
			connect.NewRequest(&ladulasv1.ClaimExecutionRequest{Claim: claim}))
		if err != nil {
			return fmt.Errorf("tell %s: %w", record.GetName(), err)
		}

		return nil
	})
}
