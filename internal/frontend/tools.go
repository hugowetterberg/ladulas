package frontend

import (
	"context"
	"fmt"
	"math"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/child"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// The tool rules (decision BC), as the desktop application and the terminal
// reach them.
//
// These go straight to the control socket rather than through the bridge, on
// purpose. pkg/bridge is the phone's surface as much as the desktop's, and a
// rule route in it would be a route the phone's core serves; leaving it out is
// what makes "the phone never writes a rule" a fact about the code rather than
// a check somebody has to keep.

// ToolRule is one tool rule, with its match as the JSON a rules file holds.
type ToolRule struct {
	ID      string
	Match   string
	Class   string
	Effect  string
	Reason  string
	Expires *time.Time
}

// ToolRules is the rule list and, when a request was named, how the rules
// and a candidate rule fare against it.
type ToolRules struct {
	Rules               []ToolRule
	ReadOnlyAutoApprove bool
	Path                string

	// Matched is the ids of the rules that match the named request.
	Matched []string
	// Proposed is the rule "always allow this" would save.
	Proposed *ToolRule
	// CandidateMatches says the candidate matches the named request, and
	// CandidateProblem why it is not a usable rule, when it is not.
	CandidateMatches bool
	CandidateProblem string

	// Subject is the named request, as rules see it, when one was named.
	Subject *ToolRuleSubject

	// SavedID is the id a SaveToolRule saved the rule under: its own, or
	// the one the daemon derived for a rule sent without one.
	SavedID string

	// Problems are the rows the daemon does not believe (decision BP).
	// While there are any, no rule allows anything.
	Problems []RuleProblem
	// Loaded says the rules are loaded, which they are only while the
	// store is unsealed.
	Loaded bool
}

// RuleProblem is one thing the daemon does not believe about the rules.
type RuleProblem struct {
	// Rule is the row DeleteToolRule clears it by, empty when no row
	// stands for it and SignToolRules clears it instead.
	Rule string
	Text string
}

// ToolRuleSubject is the request a rule is being written from: what an
// editor draws the command line from, and lets somebody pin part of.
type ToolRuleSubject struct {
	Kind    string
	Command string
	Argv    []string
	Server  string
	Tool    string
	EnvFile string
	Refs    []string
	// LiteralArgs is how many leading arguments are plain words, which is
	// where an argument selector starts.
	LiteralArgs int
}

// ToolRules lists the rules. With a request id it also checks them against
// that request, and with a candidate it checks the candidate too: the live
// check a rule editor draws beside the rule being written.
func (f *Frontend) ToolRules(requestID string, candidate *ToolRule) (ToolRules, error) {
	ctx, cancel := call()
	defer cancel()

	req := &ladulasv1.ToolRulesRequest{RequestId: requestID}
	if candidate != nil {
		req.Candidate = toolRuleToWire(*candidate)
	}

	resp, err := f.client.ToolRules(ctx, connect.NewRequest(req))
	if err != nil {
		return ToolRules{}, fmt.Errorf("read the tool rules: %w", err)
	}

	return toolRulesOf(resp.Msg), nil
}

// ProposeToolRule proposes a rule from the waiting request with the given
// id that pins its first argvPrefix arguments verbatim and lets "**" take
// the rest: the window's argument selector, asked again on every move. The
// daemon makes the proposal, id and all, so the window does not have to.
func (f *Frontend) ProposeToolRule(requestID string, argvPrefix int) (ToolRules, error) {
	ctx, cancel := call()
	defer cancel()

	n := int32(min(max(argvPrefix, 0), math.MaxInt32))

	resp, err := f.client.ToolRules(ctx, connect.NewRequest(
		&ladulasv1.ToolRulesRequest{RequestId: requestID, ArgvPrefix: &n}))
	if err != nil {
		return ToolRules{}, fmt.Errorf("propose a rule: %w", err)
	}

	return toolRulesOf(resp.Msg), nil
}

// SaveToolRule adds a rule or replaces the one with its id.
func (f *Frontend) SaveToolRule(rule ToolRule) (ToolRules, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SaveToolRule(ctx, connect.NewRequest(
		&ladulasv1.SaveToolRuleRequest{Rule: toolRuleToWire(rule)}))
	if err != nil {
		return ToolRules{}, fmt.Errorf("save the rule: %w", err)
	}

	return toolRulesOf(resp.Msg), nil
}

// DeleteToolRule removes a rule.
func (f *Frontend) DeleteToolRule(id string) (ToolRules, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.DeleteToolRule(ctx, connect.NewRequest(
		&ladulasv1.DeleteToolRuleRequest{Id: id}))
	if err != nil {
		return ToolRules{}, fmt.Errorf("delete the rule: %w", err)
	}

	return toolRulesOf(resp.Msg), nil
}

// SignToolRules signs the rules in force again as they stand: what clears
// a problem no row stands for.
func (f *Frontend) SignToolRules() (ToolRules, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SignToolRules(ctx, connect.NewRequest(&ladulasv1.SignToolRulesRequest{}))
	if err != nil {
		return ToolRules{}, fmt.Errorf("sign the rules: %w", err)
	}

	return toolRulesOf(resp.Msg), nil
}

// SetReadOnlyAutoApprove turns read-only auto-approval on or off.
func (f *Frontend) SetReadOnlyAutoApprove(enabled bool) (ToolRules, error) {
	ctx, cancel := call()
	defer cancel()

	resp, err := f.client.SetReadOnlyAutoApprove(ctx, connect.NewRequest(
		&ladulasv1.SetReadOnlyAutoApproveRequest{Enabled: enabled}))
	if err != nil {
		return ToolRules{}, fmt.Errorf("set read-only auto-approval: %w", err)
	}

	return toolRulesOf(resp.Msg), nil
}

func toolRulesOf(msg *ladulasv1.ToolRulesResponse) ToolRules {
	out := ToolRules{
		ReadOnlyAutoApprove: msg.GetReadOnlyAutoApprove(),
		Path:                msg.GetPath(),
		Matched:             msg.GetMatched(),
		CandidateMatches:    msg.GetCandidateMatches(),
		CandidateProblem:    msg.GetCandidateProblem(),
		SavedID:             msg.GetSavedId(),
		Loaded:              msg.GetLoaded(),
	}

	for _, p := range msg.GetProblemRows() {
		out.Problems = append(out.Problems, RuleProblem{Rule: p.GetRuleId(), Text: p.GetText()})
	}

	// A daemon from before the rows were named still says what is wrong.
	if len(out.Problems) == 0 {
		for _, text := range msg.GetProblems() {
			out.Problems = append(out.Problems, RuleProblem{Text: text})
		}
	}

	for _, rule := range msg.GetRules() {
		out.Rules = append(out.Rules, toolRuleOf(rule))
	}

	if sub := msg.GetSubject(); sub != nil {
		out.Subject = &ToolRuleSubject{
			Kind:        sub.GetKind(),
			Command:     sub.GetCommand(),
			Argv:        sub.GetArgv(),
			Server:      sub.GetServer(),
			Tool:        sub.GetTool(),
			EnvFile:     sub.GetEnvFile(),
			Refs:        sub.GetRefs(),
			LiteralArgs: int(sub.GetLiteralArgs()),
		}
	}

	if proposed := msg.GetProposed(); proposed != nil {
		rule := toolRuleOf(proposed)
		out.Proposed = &rule
	}

	return out
}

func toolRuleOf(wire *ladulasv1.ToolRule) ToolRule {
	rule := ToolRule{
		ID:     wire.GetId(),
		Match:  wire.GetMatchJson(),
		Class:  wire.GetClass(),
		Effect: wire.GetEffect(),
		Reason: wire.GetReason(),
	}

	if expires := wire.GetExpires(); expires != nil {
		at := expires.AsTime()
		rule.Expires = &at
	}

	return rule
}

func toolRuleToWire(rule ToolRule) *ladulasv1.ToolRule {
	wire := &ladulasv1.ToolRule{
		Id:        rule.ID,
		MatchJson: rule.Match,
		Class:     rule.Class,
		Effect:    rule.Effect,
		Reason:    rule.Reason,
	}

	if rule.Expires != nil {
		wire.Expires = timestamppb.New(*rule.Expires)
	}

	return wire
}

// away is what the daemon says about whether anybody is here (decision BC).
// A front end that is drawing this is attached, so it reads false unless the
// desk is soft-locked; an instance that cannot be asked counts as away, since
// nothing it cannot be asked about is answering either.
func (f *Frontend) away() bool {
	status, err := f.status()
	if err != nil {
		return true
	}

	return status.GetAway()
}

// children is the daemon's children as the window and the tray draw them
// (decision BO).
func (f *Frontend) children() []bridge.ChildView {
	status, err := f.status()
	if err != nil {
		return nil
	}

	var out []bridge.ChildView

	for _, c := range status.GetChildren() {
		out = append(out, bridge.ChildView{
			Name:     c.GetName(),
			State:    child.StateWord(c.GetState()),
			Reason:   c.GetReason(),
			Pid:      c.GetPid(),
			Restarts: c.GetRestarts(),
			LastExit: c.GetLastExit(),
		})
	}

	return out
}

// TakeExecution tells the agent machines that may ask this one that this one
// runs and resolves for them from now on (decision BE), or with claim false
// that presence decides again. It is docat's take-over, which was `T` in its
// terminal and is `T` in this one; it says which machines heard it.
//
// It is not bound by callTimeout: the daemon tells each agent machine over the
// peer channel, allowing each fifteen seconds, so an unreachable one is a wait
// rather than a fault.
func (f *Frontend) TakeExecution(claim bool) (told, unreachable []string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), takeTimeout)
	defer cancel()

	resp, err := f.client.TakeExecution(ctx, connect.NewRequest(
		&ladulasv1.TakeExecutionRequest{Claim: claim}))
	if err != nil {
		return nil, nil, fmt.Errorf("tell the agent machines: %w", err)
	}

	return resp.Msg.GetTold(), resp.Msg.GetUnreachable(), nil
}

// takeTimeout bounds TakeExecution: a minute is four unreachable agent
// machines, which is more than anybody has.
const takeTimeout = time.Minute
