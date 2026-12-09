package toolrules

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Class is what a classifying rule says a request is. Only read-only is
// defined today; the field is a string so that destructive or similar can be
// added without a format change.
type Class string

// The classes docat knows.
const (
	// ClassReadOnly describes a request that does not act on anything.
	ClassReadOnly Class = "read-only"
)

// Effect is what a deciding rule does. Deny always wins over allow,
// regardless of order.
type Effect string

// The effects a rule can have.
const (
	EffectAllow Effect = "allow"
	EffectDeny  Effect = "deny"
)

// Source is where a rule came from, so the TUI can show it.
type Source string

// The rule sources.
const (
	// SourceShipped is a default embedded in the binary by
	// internal/knowledge.
	SourceShipped Source = "shipped"
	// SourceOperator is a rule from the HPC's rules.json, written by hand
	// or by the TUI.
	SourceOperator Source = "operator"
)

// Values is a where-condition's value: a single string or a list of strings
// in JSON, always a list here. The strings are globs, and a match against
// any of them satisfies the condition.
type Values []string

// UnmarshalJSON implements json.Unmarshaler, accepting a string or an array
// of strings.
func (v *Values) UnmarshalJSON(data []byte) error {
	var one string

	if err := json.Unmarshal(data, &one); err == nil {
		*v = Values{one}

		return nil
	}

	var many []string

	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf("where value must be a string or a list of strings")
	}

	*v = Values(many)

	return nil
}

// MatchKinds are the request kinds a rule's [Match.Kind] may name, in the
// order the validation error lists them and the rule editor cycles through
// them.
var MatchKinds = []Kind{
	KindMCP,
	KindRun,
	KindSecrets,
}

// Match is a rule's condition. Every field that is set has to hold; an empty
// field is not a condition.
type Match struct {
	// Kind restricts the rule to one kind of request, one of
	// [MatchKinds]. It is compared exactly rather than as a glob: the set
	// is closed, so a typo has to be an error the operator sees rather
	// than a rule that quietly matches nothing.
	//
	// An unset Kind is not a free pass. A match that names a command line
	// -- command, argv or argv_excludes -- and says nothing about an env
	// file or its references applies to command runs only, so a rule
	// written for a `docat run` command line cannot decide the secret
	// resolution that shares it. The two are different grants: an
	// approved run's output stays on the HPC, while an approved
	// resolution hands the CPC live credentials. Naming Kind is how the
	// operator overrides that default, in either direction.
	Kind Kind `json:"kind,omitempty"`

	// Command is a glob over a published command name, for run and secret
	// resolution requests.
	Command string `json:"command,omitempty"`
	// Server is a glob over a published MCP server name.
	Server string `json:"server,omitempty"`
	// Tool is a glob over a tool name, for tools/call requests.
	Tool string `json:"tool,omitempty"`

	// Argv is matched token by token. Each pattern token is a glob over
	// one argument, with no separator character, so * matches any single
	// argument. The token ** matches zero or more remaining arguments and
	// may only appear last.
	Argv []string `json:"argv,omitempty"`
	// ArgvExcludes is a list of globs; if any argument matches any of
	// them the rule does not match. The excludes are what make
	// "read-only gh api" expressible.
	ArgvExcludes []string `json:"argv_excludes,omitempty"`

	// Where maps a dotted JSON path in the request to a value or list of
	// values. arguments.operation addresses the tool call's arguments
	// object. All conditions have to hold. This is how a combined tool
	// such as alerting_manage_rules is split into a read-only half and a
	// prompting half.
	Where map[string]Values `json:"where,omitempty"`

	// EnvFile is a glob over the env file path as given on the CPC, for
	// secret resolution requests.
	EnvFile string `json:"envfile,omitempty"`
	// Refs are globs over the secret references the env file contains.
	// All of the request's references have to be covered by one of them.
	Refs []string `json:"refs,omitempty"`
}

// IsZero reports whether the match sets no condition at all, which matches
// everything and is almost always a mistake.
//
// [Match.Kind] does not count as a condition. It narrows which requests the
// rest of the match can reach, so a match that names nothing but a kind still
// says nothing about what the request does, and an allow rule of that shape
// would hand over every resolution or every run.
func (m Match) IsZero() bool {
	return m.Command == "" && m.Server == "" && m.Tool == "" &&
		len(m.Argv) == 0 && len(m.ArgvExcludes) == 0 && len(m.Where) == 0 &&
		m.EnvFile == "" && len(m.Refs) == 0
}

// Rule is one entry of the ordered rule list. It has a [Match] and either a
// [Class] or an [Effect].
type Rule struct {
	// ID names the rule. An operator rule with the same id as a shipped
	// one replaces it, and a decision from a rule reports the id.
	ID string `json:"id"`

	Match Match `json:"match"`

	// Class classifies without deciding.
	Class Class `json:"class,omitempty"`
	// Effect decides, allow or deny.
	Effect Effect `json:"effect,omitempty"`
	// Reason travels in the error of a deny, and is shown in the TUI.
	Reason string `json:"reason,omitempty"`
	// Expires, when set, is when an allow rule stops applying. Expired
	// rules are skipped and pruned.
	Expires *time.Time `json:"expires,omitempty"`

	// Source is where the rule came from. It is set by the loader, not
	// persisted.
	Source Source `json:"-"`
	// Origin is the file the rule was read from, for the TUI. It is set
	// by the loader, not persisted.
	Origin string `json:"-"`
}

// Expired reports whether the rule has an expiry that has passed.
func (r Rule) Expired(now time.Time) bool {
	return r.Expires != nil && !now.Before(*r.Expires)
}

// Validate reports whether the rule is usable.
//
// Rule loading and the rule editor both validate through here.
func (r Rule) Validate() error {
	if r.ID == "" {
		return fmt.Errorf("rule has no id")
	}

	if r.Class == "" && r.Effect == "" {
		return fmt.Errorf("rule %q has neither a class nor an effect", r.ID)
	}

	if r.Class != "" && r.Effect != "" {
		return fmt.Errorf("rule %q has both a class and an effect", r.ID)
	}

	if r.Effect != "" && r.Effect != EffectAllow && r.Effect != EffectDeny {
		return fmt.Errorf("rule %q has unknown effect %q", r.ID, r.Effect)
	}

	if r.Match.IsZero() {
		return fmt.Errorf("rule %q has an empty match", r.ID)
	}

	if r.Match.Kind != "" && !slices.Contains(MatchKinds, r.Match.Kind) {
		known := make([]string, 0, len(MatchKinds))

		for _, k := range MatchKinds {
			known = append(known, string(k))
		}

		return fmt.Errorf("rule %q matches unknown request kind %q, want one of %s",
			r.ID, r.Match.Kind, strings.Join(known, ", "))
	}

	for i, tok := range r.Match.Argv {
		if tok == ArgvRest && i != len(r.Match.Argv)-1 {
			return fmt.Errorf("rule %q has %s before the last argv token", r.ID, ArgvRest)
		}
	}

	return nil
}

// Classification is what [Ruleset.Evaluate] found for a request: the effect
// rule that decides it, if any, and the class rule that describes it, if
// any. The TUI shows the rule that matched, which is why both are named.
type Classification struct {
	// Effect is the decision the rules reached, or empty when no effect
	// rule matched.
	Effect Effect
	// EffectRule is the rule behind Effect.
	EffectRule *Rule
	// Class is what the request was classified as, or empty when no class
	// rule matched.
	Class Class
	// ClassRule is the rule behind Class.
	ClassRule *Rule

	// Matched holds the ids of every rule that matched, in evaluation
	// order. Because deny wins over allow regardless of order and only the
	// first rule of each sort is named above, this is what shows the
	// operator that a rule they wrote was matched but overridden.
	Matched []string
}

// ReadOnly reports whether the request was classified read-only.
func (c Classification) ReadOnly() bool {
	return c.Class == ClassReadOnly
}

// Decides reports whether an effect rule matched, so the pipeline is done
// before it reaches auto-approve or a provider.
func (c Classification) Decides() bool {
	return c.Effect != ""
}

// RuleID names the rule that decided, or classified when nothing decided.
func (c Classification) RuleID() string {
	switch {
	case c.EffectRule != nil:
		return c.EffectRule.ID
	case c.ClassRule != nil:
		return c.ClassRule.ID
	default:
		return ""
	}
}

// Reason is the deciding rule's reason, for the error shown to Claude.
func (c Classification) Reason() string {
	if c.EffectRule == nil {
		return ""
	}

	return c.EffectRule.Reason
}
