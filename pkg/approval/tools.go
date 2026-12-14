package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Tool-use and secret-resolution requests (decision BC).
//
// These are the first kinds the engine decides that are not signatures: an
// agent asking for a tool to be run with this machine's credentials, or for an
// env file's secrets to be handed to its command. Nothing is signed and there
// is no payload to verify against, so every fact on the card is the word of
// the program that relayed it, and most of it is the agent machine's word
// relayed again.
//
// They are decided by rules of their own rather than by the signing policy.
// The signing policy is a hand-edited file no surface may write, and a prompt
// may grant a timed promise over a key and never a standing rule — because a
// standing rule that approves a signature is what Ladulås exists to prevent.
// For a tool the opposite holds: `gh pr view` asked fifty times is answered by
// a rule, written at a front end with the request in front of you. So rules
// are per kind, and the engine asks ToolRules about these kinds and nothing
// else, and asks neither the policy nor the grants about them.
//
// The other half of the decision is away mode. A rule that allows runs with
// nobody watching, and the holder is a daemon that is always up — unlike
// docat's HPC, which was "up" only while its terminal was open. So while no
// local front end is attached, allow rules and read-only auto-approval stop
// answering, and every request goes to a person, which in practice is a
// phone. Deny rules keep answering: refusing needs nobody's attention.

// ToolRules decides tool-use and secret-resolution requests. It is
// internal/toolrules in the daemon; the engine needs only the verdict.
type ToolRules interface {
	// Evaluate says what the rules make of a request. An error is a rule
	// that could not be evaluated, and denies the request: a broken rule is
	// the operator's to fix, and guessing which way it would have decided is
	// not the engine's to do.
	Evaluate(msg *ladulasv1.ApprovalRequest, now time.Time) (ToolVerdict, error)
}

// ToolVerdict is what the tool rules found for a request.
type ToolVerdict struct {
	// Effect is "allow", "deny", or empty when no deciding rule matched.
	Effect string
	// Rule is the id of the rule behind Effect, and Reason its reason.
	Rule   string
	Reason string
	// ReadOnly says a class rule described the request as read-only, and
	// ClassRule names it.
	ReadOnly  bool
	ClassRule string
	// AutoApproveReadOnly is the setting that lets a read-only request be
	// approved without asking.
	AutoApproveReadOnly bool
	// Withheld, when set, is why no rule may answer this request yes: an
	// allow rule and read-only auto-approval leave it to a person, and the
	// sentence goes on the card. Deny rules are not withheld. The rules set
	// it when they cannot vouch for themselves (decision BP).
	Withheld string
}

// The effects a ToolVerdict can carry.
const (
	ToolEffectAllow = "allow"
	ToolEffectDeny  = "deny"
)

// IsToolKind reports whether a kind is decided by the tool rules rather than
// by the signing policy.
func IsToolKind(kind ladulasv1.RequestKind) bool {
	return kind == ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE ||
		kind == ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION
}

// SetToolRules puts the tool rules in force. Nil means no rules, which is a
// prompt for every tool request.
//
// Requests already waiting are looked at again under the new rules, as they
// are whenever the rules change (ReconsiderToolRequests).
func (e *Engine) SetToolRules(rules ToolRules) {
	e.mu.Lock()
	e.toolRules = rules
	e.mu.Unlock()

	e.ReconsiderToolRequests()
}

func (e *Engine) currentToolRules() ToolRules {
	e.mu.RLock()
	defer e.mu.RUnlock()

	return e.toolRules
}

// Away reports whether nobody is at this instance: no local front end is
// attached, or the one that is sits behind a soft lock (decision BC). While
// it is true, tool rules that allow and read-only auto-approval do not answer.
//
// It counts LocalPrompt handlers only — the screens somebody at this machine
// answers on — which is narrower than HasLocalApprover: a pairing command's
// session can answer its own pairing, but it is not somebody at the desk.
func (e *Engine) Away() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()

	if e.softLocked {
		return true
	}

	for _, h := range e.handlers {
		if _, here := h.(LocalPrompt); here {
			return false
		}
	}

	return true
}

// decideTool is decide for the tool kinds: the hard rules that are theirs, a
// deny rule, then an allow rule or read-only auto-approval unless nobody is
// here, then a person.
func (e *Engine) decideTool(
	ctx context.Context, req *Request, policy *Policy,
) (*ladulasv1.ApprovalResponse, *ladulasv1.SignedApproval) {
	msg := req.Msg

	if !toolOperationMatches(msg) {
		return deny(ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE,
			"the request does not say what it would run"), nil
	}

	// A request from a peer is that peer asking a person here — this is how
	// a phone is asked about the holder's tool requests. The rules here are
	// about what this machine runs with its own credentials, and the
	// requester's rules have already had their say on its side, so a peer's
	// request goes to a person and never to a rule.
	if req.Origin != OriginLocal {
		return e.prompt(ctx, req, policy)
	}

	if rules := e.currentToolRules(); rules != nil {
		resp, warnings := toolRuleDecision(rules, msg, e.Away(), e.now())
		if resp != nil {
			e.notify(req, resp)

			return resp, nil
		}

		// A warning the card already carries — a strict secret, rendered
		// from the request — is not said twice.
		for _, w := range warnings {
			if !slices.Contains(req.Prompt.Warnings, w) {
				req.Prompt.Warnings = append(req.Prompt.Warnings, w)
			}
		}
	}

	return e.prompt(ctx, req, policy)
}

// toolRuleDecision is what the tool rules make of a local request: a deny
// rule denies, and an allow rule or read-only auto-approval approves unless
// nobody is here. A nil response leaves the request to a person, with the
// warnings its card should carry about what the rules would have done.
//
// It is the one statement of these semantics, shared by a request being
// decided at submit and by a waiting request being looked at again because
// the rules changed under it (ReconsiderToolRequests), so that the two cannot
// come to different answers about the same request and the same rules.
func toolRuleDecision(
	rules ToolRules, msg *ladulasv1.ApprovalRequest, away bool, now time.Time,
) (*ladulasv1.ApprovalResponse, []string) {
	verdict, err := rules.Evaluate(msg, now)
	if err != nil {
		return deny(ladulasv1.DecisionSource_DECISION_SOURCE_POLICY,
			fmt.Sprintf("a tool rule is broken: %v", err)), nil
	}

	var warnings []string

	if verdict.Effect == ToolEffectDeny {
		return deny(ladulasv1.DecisionSource_DECISION_SOURCE_POLICY,
			ruleReason(verdict.Rule, verdict.Reason)), nil
	}

	// Nothing may say yes: the card says why, and which rule would have.
	if verdict.Withheld != "" {
		warnings = append(warnings, verdict.Withheld)

		switch {
		case verdict.Effect == ToolEffectAllow:
			warnings = append(warnings, fmt.Sprintf(
				"rule %s would allow this, and is not answering", verdict.Rule))
		case verdict.ReadOnly && verdict.AutoApproveReadOnly:
			warnings = append(warnings,
				"this is read-only and would be approved, and is not")
		}

		return nil, warnings
	}

	switch verdict.Effect {
	case ToolEffectAllow:
		if !away {
			resp := approve(ladulasv1.DecisionSource_DECISION_SOURCE_POLICY,
				verdict.Rule)
			resp.NotifyOnly = true

			return resp, nil
		}

		warnings = append(warnings, fmt.Sprintf(
			"rule %s would allow this, but nobody is at this machine", verdict.Rule))
	}

	if verdict.Effect == "" && verdict.ReadOnly && verdict.AutoApproveReadOnly {
		if !away {
			reason := "read-only, by rule " + verdict.ClassRule
			if verdict.ClassRule == "" {
				reason = "read-only, by the broker's word"
			}

			resp := approve(ladulasv1.DecisionSource_DECISION_SOURCE_POLICY, reason)
			resp.NotifyOnly = true

			return resp, nil
		}

		warnings = append(warnings,
			"this is read-only and would be approved, but nobody is at this machine")
	}

	return nil, warnings
}

// ReconsiderToolRequests puts every tool request that is waiting on a person
// in front of the tool rules again, and settles the ones they now decide. It
// is called whenever the rules change: a rule saved at a card is meant to
// answer the request on that card too, and having to write the rule and then
// approve the request it was written from was asking twice (decision BC).
//
// Only what the rules would have decided at submit is decided here, by the
// same function: a local request, a deny rule always, an allow rule or
// read-only auto-approval only while somebody is here. A request from a peer
// is a person's and stays one.
//
// The answer goes into the request's own loop rather than being written
// anywhere on the side, so it is settled the way an approver's answer is —
// audited, logged, the other cards withdrawn, the requester answered — and a
// person answering at the same moment is the same race as two approvers
// answering at once: whichever the loop takes first is the answer, and the
// other is dropped (inflight.rule).
func (e *Engine) ReconsiderToolRequests() {
	rules := e.currentToolRules()
	if rules == nil {
		return
	}

	away := e.Away()

	for _, flight := range e.waiting() {
		msg := flight.req.Msg

		if !IsToolKind(msg.GetKind()) || flight.origin != OriginLocal {
			continue
		}

		// The warnings are dropped: the card they would have gone on is
		// already on a screen, and what it says about the rules is a
		// sentence about them as they were.
		resp, _ := toolRuleDecision(rules, msg, away, e.now())
		if resp == nil {
			continue
		}

		if flight.rule(resp) {
			e.log.Debug("a changed tool rule answered a waiting request",
				"request_id", msg.GetRequestId(),
				"decision", resp.GetDecision().String(),
				"reason", resp.GetReason())
		}
	}
}

func ruleReason(rule, reason string) string {
	if reason == "" {
		return rule
	}

	return rule + ": " + reason
}

// toolOperationMatches reports whether the request carries the operation its
// kind says it does, and names something to run.
func toolOperationMatches(msg *ladulasv1.ApprovalRequest) bool {
	switch msg.GetKind() {
	case ladulasv1.RequestKind_REQUEST_KIND_TOOL_USE:
		tool := msg.GetToolUse()

		return tool != nil && (tool.GetCommand() != "" || tool.GetServer() != "")
	case ladulasv1.RequestKind_REQUEST_KIND_SECRET_RESOLUTION:
		res := msg.GetSecretResolution()

		// An env file, or a reveal: `ladulas secrets get` prints one
		// reference and has no file to name (decision CB). Requiring the
		// file alone refused every one of them.
		return res != nil && (res.GetEnvFile() != "" || res.GetReveal())
	default:
		return false
	}
}

// The caps on what a card shows of a request's arguments. The relaying
// program caps what it sends; these keep a card legible whatever it sent.
const (
	toolSubjectLimit   = 200
	toolArgumentsLimit = 4000
)

func renderToolUse(p *Prompt, req *ladulasv1.ApprovalRequest) {
	tool := req.GetToolUse()

	switch {
	case tool.GetSessionOpen():
		p.Title = "Open " + tool.GetServer()
		p.Subject = "an MCP session, with its secrets"
	case tool.GetServer() != "" && tool.GetTool() != "":
		p.Title = fmt.Sprintf("Use %s's %s", tool.GetServer(), tool.GetTool())
		p.Subject = clip(compactJSON(tool.GetArgumentsJson()), toolSubjectLimit)
	case tool.GetServer() != "":
		p.Title = "Call " + tool.GetServer()
		p.Subject = tool.GetMethod()
	default:
		p.Title = "Run " + tool.GetCommand()
		p.Subject = clip(QuoteArgv(tool.GetArgv()), toolSubjectLimit)
	}

	renderAgent(p, tool.GetAgent())

	// What runs is not anybody's word: the server, the tool and its
	// arguments are what this machine forwards, and the command line and
	// directory are what it runs, once approved. The read-only mark is the
	// asking program's classification, and is.
	if tool.GetServer() != "" {
		p.Details = append(p.Details, Detail{Label: "Server", Value: tool.GetServer()})

		if tool.GetTool() != "" {
			p.Details = append(p.Details, Detail{Label: "Tool", Value: tool.GetTool()})
		} else if tool.GetMethod() != "" && !tool.GetSessionOpen() {
			p.Details = append(p.Details, Detail{Label: "Method", Value: tool.GetMethod()})
		}

		if args := tool.GetArgumentsJson(); args != "" {
			p.Details = append(p.Details, Detail{
				Label: "Arguments", Value: clip(prettyJSON(args), toolArgumentsLimit),
			})
		}
	}

	if tool.GetCommand() != "" {
		p.Details = append(p.Details, Detail{
			Label: "Command", Value: QuoteArgv(append([]string{tool.GetCommand()}, tool.GetArgv()...)),
		})
	}

	if tool.GetCwd() != "" {
		p.Details = append(p.Details, Detail{Label: "Directory", Value: tool.GetCwd()})
	}

	if tool.GetReadOnly() {
		p.Details = append(p.Details, Detail{
			Label: "Read-only", Value: "yes, by the asking program's rules", Asserted: true,
		})
	}

	// The secrets the server or the command is configured with, which
	// approving hands it (decision BQ). They are this machine's own
	// configuration, read by the instance deciding, and nobody's word.
	for _, v := range tool.GetSecrets() {
		p.Details = append(p.Details, Detail{Label: v.GetName(), Value: strings.Join(v.GetRefs(), ", ")})
	}

	for _, v := range tool.GetSecretHeaders() {
		p.Details = append(p.Details, Detail{
			Label: "Header " + v.GetName(), Value: strings.Join(v.GetRefs(), ", "),
		})
	}

	renderVaultAddr(p, tool.GetVaultAddr(), append(slices.Clone(tool.GetSecrets()), tool.GetSecretHeaders()...))

	renderMatchedRule(p, tool.GetMatchedRule(), tool.GetMatchedRuleOrigin())

	// Which of the secrets are strict is the daemon's word, from its own
	// marks (decision BP), as on a secret resolution's card.
	if strict := tool.GetStrictRefs(); len(strict) > 0 {
		p.Warnings = append(p.Warnings, StrictWarning(strict))
	}

	if tool.GetTruncated() {
		p.Warnings = append(p.Warnings,
			"the request was cut short to fit; what runs is longer than what is shown")
	}
}

func renderSecretResolution(p *Prompt, req *ladulasv1.ApprovalRequest) {
	res := req.GetSecretResolution()

	machine := res.GetAgent().GetMachine()
	if machine == "" {
		machine = "the agent machine"
	}

	p.Title = "Hand secrets to " + machine
	p.Subject = res.GetEnvFile()

	if res.GetReveal() {
		p.Title = "Print a secret in a terminal"
		p.Subject = QuoteArgv(res.GetArgv())
	}

	if res.GetCommand() != "" && !res.GetReveal() {
		p.Title = fmt.Sprintf("Hand secrets to %s for %s", machine, res.GetCommand())
	}

	renderAgent(p, res.GetAgent())

	// The env file's path and the command and directory the values are for
	// are the agent machine's account; the references are what this
	// machine resolves and hands over, and are not.
	if res.GetEnvFile() != "" {
		p.Details = append(p.Details, Detail{Label: "Env file", Value: res.GetEnvFile(), Asserted: true})
	}

	// Only what is handed over is listed. A variable whose value is written
	// out in the env file is already the asker's, and a card full of them
	// buries the references the decision is about.
	for _, v := range res.GetVariables() {
		if len(v.GetRefs()) == 0 {
			continue
		}

		p.Details = append(p.Details, Detail{Label: v.GetName(), Value: strings.Join(v.GetRefs(), ", ")})
	}

	if len(res.GetVariables()) == 0 && len(res.GetRefs()) > 0 {
		p.Details = append(p.Details, Detail{
			Label: "References", Value: strings.Join(res.GetRefs(), ", "),
		})
	}

	if res.GetCommand() != "" {
		p.Details = append(p.Details, Detail{
			Label: "For", Value: QuoteArgv(append([]string{res.GetCommand()}, res.GetArgv()...)),
			Asserted: true,
		})
	}

	if res.GetCwd() != "" {
		p.Details = append(p.Details, Detail{Label: "Directory", Value: res.GetCwd(), Asserted: true})
	}

	renderVaultAddr(p, res.GetVaultAddr(), res.GetVariables())

	renderMatchedRule(p, res.GetMatchedRule(), res.GetMatchedRuleOrigin())

	if strict := res.GetStrictRefs(); len(strict) > 0 {
		p.Warnings = append(p.Warnings, StrictWarning(strict))
	}

	p.Warnings = append(p.Warnings, fmt.Sprintf(
		"approving hands %s the secret values themselves, not the output of a command", machine))
}

// renderVaultAddr says which Vault the vault:// references among vars are
// read from, when there are any and the daemon said.
func renderVaultAddr(p *Prompt, addr string, vars []*ladulasv1.SecretVariable) {
	if addr == "" {
		return
	}

	for _, v := range vars {
		for _, ref := range v.GetRefs() {
			if strings.HasPrefix(ref, "vault://") {
				p.Details = append(p.Details, Detail{Label: "Vault", Value: addr})

				return
			}
		}
	}
}

// StrictWarning is what a card says about a request that names strict
// secrets (decision BP), and what the tool rules give as the reason none of
// them may answer it.
func StrictWarning(refs []string) string {
	return "Strict: a rule cannot answer this (" + strings.Join(refs, ", ") + ")"
}

// HandedRefs is what a request hands over, as the instance that built it said
// (decision BP): a resolution's references, or a run's or a session opening's
// configured ones, each once; those it called strict; and the Vault address
// the vault:// ones resolve against. All empty for any other kind. It is where
// a card's strict offers come from, and where the requester works them out
// again before marking on an approver's word (decision BS).
func HandedRefs(msg *ladulasv1.ApprovalRequest) (refs, strict []string, vaultAddr string) {
	if res := msg.GetSecretResolution(); res != nil {
		return res.GetRefs(), res.GetStrictRefs(), res.GetVaultAddr()
	}

	tool := msg.GetToolUse()
	if tool == nil {
		return nil, nil, ""
	}

	for _, v := range append(slices.Clone(tool.GetSecrets()), tool.GetSecretHeaders()...) {
		for _, ref := range v.GetRefs() {
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}

	return refs, tool.GetStrictRefs(), tool.GetVaultAddr()
}

func renderAgent(p *Prompt, agent *ladulasv1.AgentContext) {
	if agent.GetMachine() != "" {
		p.Details = append(p.Details, Detail{
			Label: "Agent machine", Value: agent.GetMachine(), Asserted: !agent.GetMachineProven(),
		})
	}

	if agent.GetSession() != "" {
		p.Details = append(p.Details, Detail{Label: "Session", Value: agent.GetSession(), Asserted: true})
	}

	if agent.GetClient() != "" {
		p.Details = append(p.Details, Detail{Label: "Asked through", Value: agent.GetClient()})
	}
}

func renderMatchedRule(p *Prompt, rule, origin string) {
	if rule == "" {
		return
	}

	if origin != "" {
		rule = fmt.Sprintf("%s (%s)", rule, origin)
	}

	p.Details = append(p.Details, Detail{Label: "Described by", Value: rule, Asserted: true})
}

// QuoteArgv renders a command line the way a shell would read it back:
// arguments with spaces or quotes in them are single-quoted.
func QuoteArgv(argv []string) string {
	quoted := make([]string, 0, len(argv))

	for _, arg := range argv {
		if arg != "" && !strings.ContainsAny(arg, " \t\n'\"\\$`|&;<>()*?[]{}~#") {
			quoted = append(quoted, arg)

			continue
		}

		quoted = append(quoted, "'"+strings.ReplaceAll(arg, "'", `'\''`)+"'")
	}

	return strings.Join(quoted, " ")
}

func compactJSON(raw string) string {
	var b bytes.Buffer

	if err := json.Compact(&b, []byte(raw)); err != nil {
		return raw
	}

	return b.String()
}

func prettyJSON(raw string) string {
	var b bytes.Buffer

	if err := json.Indent(&b, []byte(raw), "", "  "); err != nil {
		return raw
	}

	return b.String()
}

func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}

	cut := limit
	for cut > 0 && !utf8RuneStart(s[cut]) {
		cut--
	}

	return s[:cut] + "…"
}

func utf8RuneStart(b byte) bool {
	return b&0xC0 != 0x80
}
