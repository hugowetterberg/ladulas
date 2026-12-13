package rules

import (
	"fmt"
	"strings"
)

// Kind is what a rule does to the paths it matches.
type Kind string

const (
	// Ignore rules keep paths out of the index. A newly ignored path stays
	// on disk and simply stops being tracked.
	Ignore Kind = "ignore"
	// Demote rules take directories off inotify, to be polled instead.
	Demote Kind = "demote"
	// Approve rules are large-file approvals: a file over the large-file
	// limit is synced only if an approval in its project matches it.
	// Approvals live in the project tier only.
	Approve Kind = "approve"
)

// Valid reports whether k is a known kind.
func (k Kind) Valid() bool {
	return k == Ignore || k == Demote || k == Approve
}

// Tier is the layer a rule sits in. Later tiers override earlier ones.
type Tier string

const (
	// TierDefault is the built-in defaults layer that ships with the
	// binary. It is never stored in the database.
	TierDefault Tier = "default"
	// TierGlobal rules apply to every project in every parent folder.
	TierGlobal Tier = "global"
	// TierParent rules apply to every project in one parent folder.
	TierParent Tier = "parent"
	// TierProject rules apply to one project.
	TierProject Tier = "project"
)

// Valid reports whether t is a tier that can be stored.
func (t Tier) Valid() bool {
	return t == TierGlobal || t == TierParent || t == TierProject
}

// Owner is who a rule belongs to: a person, or an agent (decision BM).
//
// An agent may add, change and delete rules as it likes, except a person's
// ignore rules: it cannot edit, move or delete one, and a rule it adds cannot
// undo one (see Matcher.Self). The owner is recorded on demotion rules and
// large-file approvals too, and not enforced there.
type Owner string

const (
	// OwnerPerson is a rule a person set: through the app, the CLI on a
	// trusted machine, a protection a person approved, or brought in from
	// psync.
	OwnerPerson Owner = "person"
	// OwnerAgent is a rule an agent set: through MCP, the CLI on an agent
	// machine, or anything an agent machine sent.
	OwnerAgent Owner = "agent"
)

// Valid reports whether o is a known owner.
func (o Owner) Valid() bool {
	return o == OwnerPerson || o == OwnerAgent
}

// Rule is one pattern in one tier.
type Rule struct {
	// ID identifies a stored rule. Defaults have IDs of the form
	// "default:<kind>:<n>".
	ID      string
	Kind    Kind
	Tier    Tier
	Pattern Pattern
	// Owner is empty for the built-in defaults, which are nobody's.
	Owner Owner
}

// Guards reports whether the rule is a person's ignore rule, which an
// agent's rules do not overrule.
func (r *Rule) Guards() bool {
	return r.Kind == Ignore && r.Owner == OwnerPerson
}

// Match is the outcome of evaluating a path against a matcher.
type Match struct {
	// Matched is true when the path is excluded (ignored or demoted),
	// either itself or through an excluded ancestor directory.
	Matched bool
	// Rule is the rule that decided, when any rule matched. For a path
	// re-included by a negated rule, Matched is false and Rule is that
	// negated rule.
	Rule *Rule
	// Via is the ancestor directory whose exclusion excludes this path,
	// or "" when the path itself matched.
	Via string
	// Overruled is a negated rule that would have re-included the path
	// and was set aside, because it is not a person's and a person's
	// ignore rule excludes the path.
	Overruled *Rule
}

// Matcher evaluates one kind of rule, across all layers, for one project.
type Matcher struct {
	rules []Rule
}

// NewMatcher builds a matcher from rules in evaluation order: defaults
// first, then global, parent and project. Later rules win.
func NewMatcher(rules []Rule) *Matcher {
	return &Matcher{rules: rules}
}

// Rules returns the matcher's rules in evaluation order.
func (m *Matcher) Rules() []Rule {
	return m.rules
}

// Self evaluates the path on its own, without looking at its ancestors.
// The scanner uses it while walking, because it never descends into an
// excluded directory, so every ancestor of what it sees is already known
// not to be excluded.
//
// Later rules win, with one exception (decision BM): a negation that is not
// a person's does not re-include a path that a person's ignore rules
// exclude. Whether they do is read from the person's rules alone, in the
// same order, so a person's own "!keep.log" still re-includes what their
// "*.log" ignores, and an agent's "!secrets/" in the project tier does not
// undo a person's global "secrets/". Only the path itself is decided here;
// Path applies the same to every ancestor, which is what keeps an agent
// from re-including a directory a person excluded, or anything inside it.
func (m *Matcher) Self(rel string, isDir bool) Match {
	if m == nil {
		return Match{}
	}

	res := m.decide(rel, isDir, false)

	// Only a negation that is not a person's can have re-included what
	// the person's rules exclude: if the deciding rule is the person's,
	// it is also the last of their rules to match.
	if res.Matched || res.Rule == nil || res.Rule.Owner == OwnerPerson {
		return res
	}

	guard := m.decide(rel, isDir, true)
	if guard.Matched {
		guard.Overruled = res.Rule

		return guard
	}

	return res
}

// decide is the last matching rule, of every rule or of a person's ignore
// rules only.
func (m *Matcher) decide(rel string, isDir bool, guardsOnly bool) Match {
	for i := len(m.rules) - 1; i >= 0; i-- {
		r := &m.rules[i]
		if guardsOnly && !r.Guards() {
			continue
		}

		if r.Pattern.Match(rel, isDir) {
			return Match{Matched: !r.Pattern.Negate, Rule: r}
		}
	}

	return Match{}
}

// Path evaluates a path including its ancestors: a path inside an excluded
// directory is excluded, whatever rules say about the path itself.
func (m *Matcher) Path(rel string, isDir bool) Match {
	if m == nil {
		return Match{}
	}

	for i := 0; i < len(rel); i++ {
		if rel[i] != '/' {
			continue
		}

		dir := rel[:i]

		res := m.Self(dir, true)
		if res.Matched {
			res.Via = dir

			return res
		}
	}

	return m.Self(rel, isDir)
}

// Engine holds the ignore and demotion matchers for one project.
type Engine struct {
	Ignore *Matcher
	Demote *Matcher
}

// Ignored reports whether a path is ignored, ancestors included.
func (e *Engine) Ignored(rel string, isDir bool) bool {
	return e != nil && e.Ignore.Path(rel, isDir).Matched
}

// Demoted reports whether a directory is demoted, by its own rule or an
// ancestor's.
func (e *Engine) Demoted(rel string) bool {
	return e != nil && e.Demote.Path(rel, true).Matched
}

// defaultIgnore covers dependency trees, which are regenerated in seconds,
// run to tens of thousands of files and hold platform-specific binaries,
// and the files Syncthing leaves behind. Rules are only ever appended:
// a default's ID is its position.
var defaultIgnore = []string{
	"node_modules/",
	".venv/",
	".stignore",
	"*.sync-conflict-*",
	".syncthing.*.tmp",
	// The marker and the file versions of a folder Syncthing synced
	// below the parent folder, such as a single project.
	".stfolder",
	".stversions/",
	"~syncthing~*.tmp",
	// What operating systems and editors leave beside the files they
	// touch, which matter most among the loose files at the top of a
	// parent folder (the root project) and are never wanted elsewhere
	// either. Added 2026-12-13.
	".DS_Store",
	"._*",
	"Thumbs.db",
	"desktop.ini",
	".*.sw?",
	"*~",
	".#*",
}

// defaultDemote covers directories that are expensive to watch: vendored
// dependencies and build output.
var defaultDemote = []string{
	"vendor/",
	"target/",
	".terraform/",
	".gradle/",
	".next/",
}

// Defaults returns the built-in defaults layer for a kind. The defaults
// ship with the binary rather than as seeded rows, so changing them in a
// release never looks like an edit that conflicts with the user's.
func Defaults(kind Kind) []Rule {
	var src []string

	switch kind {
	case Ignore:
		src = defaultIgnore
	case Demote:
		src = defaultDemote
	case Approve:
		// Nothing is approved by default.
	}

	out := make([]Rule, len(src))

	for i, s := range src {
		p, err := ParsePattern(s)
		if err != nil {
			panic(fmt.Errorf("built-in %s rule %q: %w", kind, s, err))
		}

		out[i] = Rule{
			ID:      fmt.Sprintf("default:%s:%d", kind, i),
			Kind:    kind,
			Tier:    TierDefault,
			Pattern: p,
		}
	}

	return out
}

// String describes a match for logs and status output.
func (m Match) String() string {
	if m.Rule == nil {
		return "no rule"
	}

	var b strings.Builder

	fmt.Fprintf(&b, "%s rule %q", m.Rule.Tier, m.Rule.Pattern.Source)

	if m.Via != "" {
		fmt.Fprintf(&b, " on %s", m.Via)
	}

	if m.Overruled != nil {
		fmt.Fprintf(&b, ", a person's, which an agent's %q does not undo",
			m.Overruled.Pattern.Source)
	}

	return b.String()
}
