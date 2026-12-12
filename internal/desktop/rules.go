package desktop

import (
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
)

// The tool rules on the desktop (decision BC): the Rules page, and writing a
// rule from a tool request in front of you.

// Rules is what the window needs of the tool rules. The front end is one; a
// test's fake is another.
type Rules interface {
	ToolRules(requestID string, candidate *frontend.ToolRule) (frontend.ToolRules, error)
	// ProposeToolRule is the proposal for a waiting request that pins its
	// first argvPrefix arguments: the argument selector's every move.
	ProposeToolRule(requestID string, argvPrefix int) (frontend.ToolRules, error)
	SaveToolRule(rule frontend.ToolRule) (frontend.ToolRules, error)
	DeleteToolRule(id string) (frontend.ToolRules, error)
	SetReadOnlyAutoApprove(enabled bool) (frontend.ToolRules, error)
	// SignToolRules signs the rules in force again as they stand (decision
	// BP), which clears a problem no row stands for.
	SignToolRules() (frontend.ToolRules, error)
	// TakeExecution is docat's take-over (decision BE): with claim true the
	// agent machines that ask this one run and resolve here until handed
	// back, with false presence decides again. It sits with the rules
	// because both are about who answers an agent, and both reach the
	// daemon through the front end rather than the bridge.
	TakeExecution(claim bool) (told, unreachable []string, err error)
}

var _ Rules = (*frontend.Frontend)(nil)

// IsToolKind says a card is a tool-use or secret-resolution request, which
// is a card a rule can be written from.
func IsToolKind(kind string) bool {
	return kind == "tool-use" || kind == "secret-resolution"
}

// The words on the Rules page and the rule sheet.
const (
	RulesTitle     = "Rules"
	RuleSheetTitle = "A rule for tool requests"
	WriteRuleLabel = "Write a rule for requests like this…"
	NewRuleLabel   = "New rule…"
	ReadOnlyLabel  = "Approve read-only requests without asking"
	ReadOnlyNote   = "A rule is what calls a request read-only."

	RulesNote = "These answer the tools and secrets agents ask for. " +
		"Signing is decided by the policy file, which no screen edits: a rule " +
		"that approved a signature unseen is what Ladulås is for preventing."
	AwayNote = "Nobody is at this machine, so rules that allow and " +
		"read-only approval are not answering: every request goes to a person."
	HereNote = "Somebody is at this machine, so rules that allow answer. " +
		"When no window or terminal is attached, they stop until one is."
	BackToRulesLabel = "Rules"

	// The banner over the Rules page while the daemon does not believe
	// some of the rules (decision BP), and the sidebar's mark.
	RuleProblemsHeading = "The rules were changed outside Ladulås"
	RuleProblemsNote    = "No rule allows anything until what is listed here " +
		"is cleared, so every request a rule would have answered goes to a " +
		"person. Deny rules that verify still deny."
	RuleProblemsMark = "!"
	RemoveRowLabel   = "Remove"
	RemoveRowNote    = "The row is deleted; a rule worth keeping can be " +
		"written again afterwards."
	SignRulesLabel = "Sign the rules as they stand"
	SignRulesNote  = "The rules listed on this page become the whole of " +
		"the rules, as any change to a rule would make them."
	RulesSealedNote = "The store is sealed, so no rule is loaded and every " +
		"request goes to a person."
	RuleMatchesLabel = "What it matches"
	EditAsTextLabel  = "Edit the match as text"
	SelectorLabel    = "The request's command line"
	FewerArgsLabel   = "Fewer"
	MoreArgsLabel    = "More"
	SelectorNote     = "Fewer and More (or ← and →) pin fewer or more of the " +
		"request's arguments. Pinned arguments have to be exactly these; " +
		"** takes whatever follows them."
)

// RuleEffects are the choices a rule's effect is made from, worded for a
// select, and the class or effect each one saves.
var RuleEffects = []RuleEffect{
	{Label: "Allow", Effect: "allow"},
	{Label: "Deny", Effect: "deny"},
	{Label: "Call it read-only", Class: "read-only"},
}

// RuleEffect is one choice.
type RuleEffect struct {
	Label  string
	Effect string
	Class  string
}

// RuleEffectOf is the choice a rule already makes, the first one when it
// makes none.
func RuleEffectOf(rule frontend.ToolRule) RuleEffect {
	for _, e := range RuleEffects {
		if (e.Effect != "" && e.Effect == rule.Effect) || (e.Class != "" && e.Class == rule.Class) {
			return e
		}
	}

	return RuleEffects[0]
}

// RuleExpiries are how long a rule may last, worded for a select. Zero is
// for good.
var RuleExpiries = []RuleExpiry{
	{Label: "For good"},
	{Label: "For an hour", For: time.Hour},
	{Label: "For eight hours", For: 8 * time.Hour},
	{Label: "For a day", For: 24 * time.Hour},
	{Label: "For a week", For: 7 * 24 * time.Hour},
}

// RuleExpiry is one length.
type RuleExpiry struct {
	Label string
	For   time.Duration
}

// RuleRow is a rule as a line on the Rules page.
func RuleRow(rule frontend.ToolRule, now time.Time) (title, detail string) {
	what := RuleEffectOf(rule).Label

	parts := []string{what, rule.Match}

	if rule.Reason != "" {
		parts = append(parts, rule.Reason)
	}

	if rule.Expires != nil {
		if rule.Expires.After(now) {
			parts = append(parts, "until "+rule.Expires.Local().Format("Mon 15:04"))
		} else {
			parts = append(parts, "expired")
		}
	}

	return rule.ID, strings.Join(parts, " · ")
}

// CheckLine is what the live check under a rule being written says about
// the request it is being written from.
func CheckLine(check frontend.ToolRules) string {
	switch {
	case check.CandidateProblem != "":
		return "Not a usable rule yet: " + check.CandidateProblem
	case check.CandidateMatches:
		return "Matches this request."
	default:
		return "Does not match this request."
	}
}

// The words on the Rules page's "Where agents' requests run" section.
const (
	ExecutionHeading = "Where agent machines' requests run"
	ExecutionNote    = "An agent machine runs its commands and resolves its " +
		"secrets on one trusted machine: by default the one somebody is at. " +
		"Taking it pins it here, whoever is at which desk, until it is handed back."
	TakeExecutionLabel    = "Run them here"
	ReleaseExecutionLabel = "Let presence decide"
)

// Took is what to say after TakeExecution answered, and whether it is a
// complaint. claim is which way it was asked.
func Took(claim bool, told, unreachable []string) (string, bool) {
	switch {
	case len(told) == 0 && len(unreachable) == 0:
		return "No agent machine asks this one.", true
	case len(unreachable) > 0 && claim:
		return "Runs here now for " + namesOr(told, "none") +
			"; could not reach " + strings.Join(unreachable, ", ") + ".", true
	case len(unreachable) > 0:
		return "Handed back for " + namesOr(told, "none") +
			"; could not reach " + strings.Join(unreachable, ", ") + ".", true
	case claim:
		return "Agent machines' requests run here now: " + strings.Join(told, ", ") + ".", false
	default:
		return "Presence decides again for " + strings.Join(told, ", ") + ".", false
	}
}

func namesOr(names []string, none string) string {
	if len(names) == 0 {
		return none
	}

	return strings.Join(names, ", ")
}
