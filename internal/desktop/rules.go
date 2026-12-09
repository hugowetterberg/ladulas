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
	SaveToolRule(rule frontend.ToolRule) (frontend.ToolRules, error)
	DeleteToolRule(id string) (frontend.ToolRules, error)
	SetReadOnlyAutoApprove(enabled bool) (frontend.ToolRules, error)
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
	ReadOnlyLabel  = "Approve requests a rule calls read-only without asking"

	RulesNote = "These answer the tools and secrets agents ask for. " +
		"Signing is decided by the policy file, which no screen edits: a rule " +
		"that approved a signature unseen is what Ladulås is for preventing."
	AwayNote = "Nobody is at this machine, so rules that allow and " +
		"read-only approval are not answering: every request goes to a person."
	HereNote = "Somebody is at this machine, so rules that allow answer. " +
		"When no window or terminal is attached, they stop until one is."
	MatchNote = "The match is the JSON a docat rules file uses: command, " +
		"argv (* is one argument, ** the rest), argv_excludes, server, tool, " +
		"where, envfile, refs, kind."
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
