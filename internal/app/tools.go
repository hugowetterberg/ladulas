package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/broker"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/internal/toolrules"
	"github.com/hugowetterberg/ladulas/pkg/identity"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Tool-use and secret-resolution requests on the control socket (decision
// BC): asking for a decision, and the rules that answer them.

// maxDecisionTimeout bounds how long a caller may ask the engine to wait,
// which is the longest a surface may set the signing budget to.
const maxDecisionTimeout = 24 * time.Hour

// RequestDecision submits a tool-use or secret-resolution request to the
// engine and waits for the answer.
//
// The requester is this machine and the process at the socket, as for a
// signing request: the agent machine the request is about is a field of the
// operation, drawn as that program's word, and never the requester, because
// nothing has proved it is anybody.
func (s *controlService) RequestDecision(
	ctx context.Context, req *connect.Request[ladulasv1.RequestDecisionRequest],
) (*connect.Response[ladulasv1.RequestDecisionResponse], error) {
	if _, err := s.vault(); err != nil {
		return nil, err
	}

	msg := &ladulasv1.ApprovalRequest{
		RequestId: identity.NewRequestID(),
		CreatedAt: timestamppb.Now(),
	}

	// Only the broker's channel carries a machine the peer channel proved;
	// a program on the control socket may name any machine it likes, and
	// it is drawn as that program's word.
	if !viaBrokerChannel(ctx) {
		unprove(req.Msg.GetToolUse().GetAgent())
		unprove(req.Msg.GetSecretResolution().GetAgent())
	}

	var configured configuredValues

	switch op := req.Msg.GetOperation().(type) {
	case *ladulasv1.RequestDecisionRequest_ToolUse:
		msg.Kind = ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE
		msg.Operation = &ladulasv1.ApprovalRequest_ToolUse{ToolUse: op.ToolUse}

		// The configured secrets of a published command or server
		// (decision BQ) go to the broker and to nobody else: a program
		// on the control socket gets a decision, never a value, so the
		// card of its request names none.
		if viaBrokerChannel(ctx) {
			var err error

			if configured, err = s.app.configuredSecrets(op.ToolUse); err != nil {
				return nil, err
			}
		} else {
			op.ToolUse.Secrets, op.ToolUse.SecretHeaders = nil, nil
			op.ToolUse.StrictRefs, op.ToolUse.VaultAddr = nil, ""

			if op.ToolUse.GetSessionOpen() {
				op.ToolUse.Method = broker.OpenMethod
			}
		}
	case *ladulasv1.RequestDecisionRequest_SecretResolution:
		// Which references are strict is this machine's to say, never the
		// caller's (decision BP).
		// The caller resolves the file itself, so the Vault address it
		// resolves against is unknown here, and a Vault mark at any
		// address counts.
		if op.SecretResolution != nil {
			op.SecretResolution.VaultAddr = ""
			op.SecretResolution.StrictRefs = s.app.StrictReferences("", op.SecretResolution.GetRefs())
		}
		msg.Kind = ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION
		msg.Operation = &ladulasv1.ApprovalRequest_SecretResolution{
			SecretResolution: op.SecretResolution,
		}
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("a decision request names a tool use or a secret resolution"))
	}

	if err := setDecisionTimeout(msg, req.Msg.GetTimeout()); err != nil {
		return nil, err
	}

	requester := s.app.requesterInfo()
	requester.Local = true
	requester.Process = localapi.PeerFrom(ctx)
	msg.Requester = requester

	resp, signed, err := s.app.Engine().SubmitSigned(ctx, msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal,
			fmt.Errorf("approval: %w", err))
	}

	out := &ladulasv1.RequestDecisionResponse{
		Decision:  resp.GetDecision(),
		Source:    resp.GetSource(),
		Reason:    resp.GetReason(),
		Approver:  resp.GetApprover(),
		Signed:    signed,
		RequestId: msg.GetRequestId(),
	}

	if resp.GetDecision() != ladulasv1.Decision_DECISION_APPROVE || configured.empty() {
		return connect.NewResponse(out), nil
	}

	// Resolved with this machine's credentials for the broker, which
	// uses them for this run or this session and keeps them nowhere.
	// Safe because the engine has just approved this request with every
	// reference on its card, the references are the ones this machine's
	// own configuration gives the entry the request names, and the
	// values go only over the broker's channel (decision BQ).
	out.SecretEnv, out.SecretHeaders, err = s.app.resolveConfigured(ctx, configured)
	if err != nil {
		return nil, err
	}

	return connect.NewResponse(out), nil
}

// ToolRules lists the tool rules, and checks them and a candidate against a
// request that is waiting, which is what a rule editor draws beside the rule
// being written.
func (s *controlService) ToolRules(
	_ context.Context, req *connect.Request[ladulasv1.ToolRulesRequest],
) (*connect.Response[ladulasv1.ToolRulesResponse], error) {
	out := s.toolRulesResponse()

	id := req.Msg.GetRequestId()
	if id == "" {
		return connect.NewResponse(out), nil
	}

	var waiting *ladulasv1.ApprovalRequest

	for _, entry := range s.app.watched.waiting(id) {
		waiting = entry.req.Msg
	}

	if waiting == nil {
		return nil, connect.NewError(connect.CodeNotFound,
			errors.New("that request is no longer waiting"))
	}

	subject, ok := toolrules.FromApproval(waiting)
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("tool rules are about tool and secrets requests only"))
	}

	now := time.Now()

	class, err := s.app.Tools.Ruleset().Evaluate(subject, now)
	if err != nil {
		out.CandidateProblem = err.Error()
	}

	out.Matched = class.Matched
	out.Subject = subjectToWire(subject)

	// The window's argument selector names how many arguments to pin, and
	// the proposal, its id included, is made here rather than there, so
	// that the window and the terminal propose the same rule.
	var opts []toolrules.ProposeOption
	if req.Msg.ArgvPrefix != nil {
		opts = append(opts, toolrules.WithArgvPrefix(int(req.Msg.GetArgvPrefix())))
	}

	proposedID := s.app.Tools.Ruleset().UniqueID(toolrules.ProposeID(subject, opts...))

	out.Proposed = ruleToWire(toolrules.ProposeAllow(subject,
		append(opts, toolrules.WithProposedID(proposedID))...))

	if candidate := req.Msg.GetCandidate(); candidate != nil {
		out.CandidateMatches, out.CandidateProblem = checkCandidate(candidate, subject)
	}

	return connect.NewResponse(out), nil
}

// subjectToWire is the request a rule is being written from, for the
// editor to draw.
func subjectToWire(req toolrules.Request) *ladulasv1.ToolRuleSubject {
	return &ladulasv1.ToolRuleSubject{
		Kind:        string(req.Kind),
		Command:     req.Command,
		Argv:        req.Argv,
		Server:      req.Server,
		Tool:        req.Tool,
		EnvFile:     req.EnvFile,
		Refs:        req.Refs,
		LiteralArgs: int32(min(toolrules.LiteralArgs(req.Argv), math.MaxInt32)),
	}
}

// checkCandidate says whether a rule somebody is writing matches the request
// in front of them, or why it is not a usable rule. The problem is an answer
// for the editor rather than a failed call: a half-written rule is the normal
// state of one being written.
func checkCandidate(
	candidate *ladulasv1.ToolRule, subject toolrules.Request,
) (bool, string) {
	rule, err := ruleFromWire(candidate)
	if err != nil {
		return false, err.Error()
	}

	// A rule being written has no id until it is saved (SaveToolRule), and
	// its not having one yet is not a problem with it.
	if strings.TrimSpace(rule.ID) == "" {
		rule.ID = toolrules.MatchID(rule.Match)
	}

	if err := rule.Validate(); err != nil {
		return false, err.Error()
	}

	if err := rule.Match.ValidatePatterns(); err != nil {
		return false, err.Error()
	}

	matches, err := rule.Match.Matches(subject)
	if err != nil {
		return false, err.Error()
	}

	return matches, ""
}

// SaveToolRule adds a tool rule or replaces the one with its id.
//
// A rule with no id is a new one, and is named here from what it matches
// (decision BC): the window does not ask a person for a name, because what
// the name would say is already in the match. The response's saved_id says
// what it was called. A rule that comes with an id keeps it, which is what
// editing one is.
//
// Saving it also settles the waiting requests it now decides: the store
// tells the engine the rules changed (App.toolRulesChanged).
func (s *controlService) SaveToolRule(
	_ context.Context, req *connect.Request[ladulasv1.SaveToolRuleRequest],
) (*connect.Response[ladulasv1.ToolRulesResponse], error) {
	rule, err := ruleFromWire(req.Msg.GetRule())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	rule.ID = assignRuleID(rule, s.app.Tools.Ruleset())

	if err := s.app.Tools.Save(rule, time.Now()); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	s.app.lifecycle(fmt.Sprintf("tool rule %s saved (%s)", rule.ID, ruleEffect(rule)))

	out := s.toolRulesResponse()
	out.SavedId = rule.ID

	return connect.NewResponse(out), nil
}

// assignRuleID is the id a rule is saved under: its own, or one derived from
// its match and made unique among the rules in force, so that a new rule is
// added rather than replacing one that happens to share its name.
func assignRuleID(rule toolrules.Rule, set *toolrules.Ruleset) string {
	if strings.TrimSpace(rule.ID) != "" {
		return rule.ID
	}

	return set.UniqueID(toolrules.MatchID(rule.Match))
}

// DeleteToolRule removes a tool rule.
func (s *controlService) DeleteToolRule(
	_ context.Context, req *connect.Request[ladulasv1.DeleteToolRuleRequest],
) (*connect.Response[ladulasv1.ToolRulesResponse], error) {
	if err := s.app.Tools.Delete(req.Msg.GetId(), time.Now()); err != nil {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	s.app.lifecycle("tool rule " + req.Msg.GetId() + " deleted")

	return connect.NewResponse(s.toolRulesResponse()), nil
}

// SignToolRules writes the rules in force as they are, signing their list
// afresh (decision BP). It is what clears a problem no row stands for; the
// rows the daemon does not believe stay reported until they are deleted.
func (s *controlService) SignToolRules(
	_ context.Context, _ *connect.Request[ladulasv1.SignToolRulesRequest],
) (*connect.Response[ladulasv1.ToolRulesResponse], error) {
	if err := s.app.Tools.Resign(time.Now()); err != nil {
		if errors.Is(err, toolrules.ErrNotLoaded) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err)
		}

		return nil, connect.NewError(connect.CodeInternal, err)
	}

	s.app.lifecycle("tool rules signed again as they stand")

	return connect.NewResponse(s.toolRulesResponse()), nil
}

// SetReadOnlyAutoApprove turns read-only auto-approval on or off.
func (s *controlService) SetReadOnlyAutoApprove(
	_ context.Context, req *connect.Request[ladulasv1.SetReadOnlyAutoApproveRequest],
) (*connect.Response[ladulasv1.ToolRulesResponse], error) {
	enabled := req.Msg.GetEnabled()

	if err := s.app.Tools.SetReadOnlyAutoApprove(enabled); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	state := "off"
	if enabled {
		state = "on"
	}

	s.app.lifecycle("read-only auto-approval turned " + state)

	return connect.NewResponse(s.toolRulesResponse()), nil
}

// ImportToolRules puts a rule document in force (decision BP): what `ladulas
// rules import` sends, in place of editing tools.json by hand. It is not a
// decided request, as a rule saved from a card is not: the rows' MACs are
// about the file, and the socket is the uid check every write here rests on.
func (s *controlService) ImportToolRules(
	_ context.Context, req *connect.Request[ladulasv1.ImportToolRulesRequest],
) (*connect.Response[ladulasv1.ToolRulesResponse], error) {
	doc, err := toolrules.ParseDocument([]byte(req.Msg.GetDocumentJson()), "the imported document")
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	if err := s.app.Tools.Import(doc, !req.Msg.GetMerge(), time.Now()); err != nil {
		if errors.Is(err, toolrules.ErrNotLoaded) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err)
		}

		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}

	how := "in place of the rules"
	if req.Msg.GetMerge() {
		how = "merged into the rules"
	}

	s.app.lifecycle(fmt.Sprintf("%d tool rules imported, %s", len(doc.Rules), how))

	return connect.NewResponse(s.toolRulesResponse()), nil
}

func (s *controlService) toolRulesResponse() *ladulasv1.ToolRulesResponse {
	out := &ladulasv1.ToolRulesResponse{
		ReadOnlyAutoApprove: s.app.Tools.ReadOnlyAutoApprove(),
		Path:                s.app.Tools.Path(),
		Problems:            s.app.Tools.Problems(),
		Loaded:              s.app.Tools.Loaded(),
	}

	for _, p := range s.app.Tools.ProblemList() {
		out.ProblemRows = append(out.ProblemRows, &ladulasv1.ToolRuleProblem{RuleId: p.Rule, Text: p.Text})
	}

	for _, rule := range s.app.Tools.Rules() {
		out.Rules = append(out.Rules, ruleToWire(rule))
	}

	return out
}

func ruleEffect(rule toolrules.Rule) string {
	if rule.Effect != "" {
		return string(rule.Effect)
	}

	return string(rule.Class)
}

func ruleToWire(rule toolrules.Rule) *ladulasv1.ToolRule {
	match, err := json.Marshal(rule.Match)
	if err != nil {
		// A match is strings, lists of strings and a map of them; it has no
		// value json cannot encode.
		match = []byte("{}")
	}

	out := &ladulasv1.ToolRule{
		Id:        rule.ID,
		MatchJson: string(match),
		Class:     string(rule.Class),
		Effect:    string(rule.Effect),
		Reason:    rule.Reason,
	}

	if rule.Expires != nil {
		out.Expires = timestamppb.New(*rule.Expires)
	}

	return out
}

func ruleFromWire(wire *ladulasv1.ToolRule) (toolrules.Rule, error) {
	if wire == nil {
		return toolrules.Rule{}, errors.New("no rule")
	}

	rule := toolrules.Rule{
		ID:     wire.GetId(),
		Class:  toolrules.Class(wire.GetClass()),
		Effect: toolrules.Effect(wire.GetEffect()),
		Reason: wire.GetReason(),
	}

	if match := wire.GetMatchJson(); match != "" {
		if err := json.Unmarshal([]byte(match), &rule.Match); err != nil {
			return toolrules.Rule{}, fmt.Errorf("read the rule's match: %w", err)
		}
	}

	if expires := wire.GetExpires(); expires != nil {
		at := expires.AsTime()
		rule.Expires = &at
	}

	return rule, nil
}

// unprove takes the proof off an agent context that arrived where anybody
// on this machine could have written it.
func unprove(agent *ladulasv1.AgentContext) {
	if agent != nil {
		agent.MachineProven = false
	}
}

// brokerChannelKey marks a call that came over the broker's channel.
type brokerChannelKey struct{}

// viaBrokerChannel says the call came from the broker ladulasd started,
// over its channel, rather than from the control socket.
func viaBrokerChannel(ctx context.Context) bool {
	on, _ := ctx.Value(brokerChannelKey{}).(bool)

	return on
}
