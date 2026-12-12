package desktop

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/toolrules"
)

// The Rules page as a list of what the rules are about, and a rule drawn as
// chips rather than as its JSON.
//
// The landing page names each top-level command and MCP server the rules
// cover, with a count; a row opens the rules about that one thing on a page
// of its own, which is RouteRules with the group's key as its ID. A rule
// is drawn as its command line — the command, then a chip per argv token,
// told apart by whether it is a literal, a glob or the "**" that takes the
// rest — and then its other conditions as chips of their own.

// The kinds of rule group.
const (
	GroupCommand = "command"
	GroupServer  = "server"
	GroupOther   = "other"
)

// RuleGroup is the rules about one command or one MCP server, or the rules
// about neither.
type RuleGroup struct {
	// Key is the group's RouteRules ID: "command:kubectl",
	// "server:grafana", or "other".
	Key  string
	Kind string
	// Name is the command or server glob as the rules spell it.
	Name  string
	Rules []frontend.ToolRule
	// Denies is how many of the rules deny.
	Denies int
}

// Title is the group's name on its row and over its page.
func (g RuleGroup) Title() string {
	if g.Kind == GroupOther {
		return "Other rules"
	}

	return g.Name
}

// Summary is the line under the group's name: what it is, and how many
// rules there are.
func (g RuleGroup) Summary() string {
	what := "Command"

	switch g.Kind {
	case GroupServer:
		what = "MCP server"
	case GroupOther:
		what = "Neither a command nor a server"
	}

	parts := []string{what, plural(len(g.Rules), "rule", "rules")}

	if g.Denies > 0 {
		parts = append(parts, plural(g.Denies, "denies", "deny"))
	}

	return strings.Join(parts, " · ")
}

// RuleGroupKey is which group a rule is in. A match that does not parse is
// in Other, where it can still be found and fixed.
func RuleGroupKey(rule frontend.ToolRule) (key, kind, name string) {
	m, err := ParseRuleMatch(rule.Match)

	switch {
	case err != nil:
		return GroupOther, GroupOther, ""
	case m.Command != "":
		return GroupCommand + ":" + m.Command, GroupCommand, m.Command
	case m.Server != "":
		return GroupServer + ":" + m.Server, GroupServer, m.Server
	default:
		return GroupOther, GroupOther, ""
	}
}

// RuleGroups sorts the rules into groups: the commands by name, then the
// servers by name, then Other when any rule is about neither. Within a group
// the rules keep the file's order.
func RuleGroups(rules []frontend.ToolRule) []RuleGroup {
	index := map[string]int{}

	var groups []RuleGroup

	for _, rule := range rules {
		key, kind, name := RuleGroupKey(rule)

		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i

			groups = append(groups, RuleGroup{Key: key, Kind: kind, Name: name})
		}

		groups[i].Rules = append(groups[i].Rules, rule)

		if rule.Effect == "deny" {
			groups[i].Denies++
		}
	}

	rank := map[string]int{GroupCommand: 0, GroupServer: 1, GroupOther: 2}

	slices.SortStableFunc(groups, func(a, b RuleGroup) int {
		if d := rank[a.Kind] - rank[b.Kind]; d != 0 {
			return d
		}

		return strings.Compare(a.Name, b.Name)
	})

	return groups
}

// RuleGroupOf is the group with the given key, which is empty when its last
// rule has gone.
func RuleGroupOf(key string, rules []frontend.ToolRule) RuleGroup {
	for _, g := range RuleGroups(rules) {
		if g.Key == key {
			return g
		}
	}

	kind, name, _ := strings.Cut(key, ":")

	return RuleGroup{Key: key, Kind: kind, Name: name}
}

// ParseRuleMatch reads a rule's match.
func ParseRuleMatch(text string) (toolrules.Match, error) {
	var m toolrules.Match

	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return toolrules.Match{}, fmt.Errorf("read the match: %w", err)
	}

	return m, nil
}

// ChipStyle is how a chip is drawn.
type ChipStyle int

// The chip styles.
const (
	// ChipCommand is the command or the server a rule is about.
	ChipCommand ChipStyle = iota
	// ChipLiteral is an argument or a name matched exactly.
	ChipLiteral
	// ChipGlob is one matched by a pattern: *, ? or […].
	ChipGlob
	// ChipRest is "**", which takes whatever arguments follow.
	ChipRest
	// ChipExclude is an argument that keeps the rule from matching.
	ChipExclude
	// ChipCondition is any other condition: where, envfile, refs, kind.
	ChipCondition
	// ChipUnpinned is an argument of a request that a rule being written
	// does not pin: dimmed, after the "**" that takes it.
	ChipUnpinned
)

// Chip is one token of a rule or of a command line, drawn.
type Chip struct {
	Text  string
	Style ChipStyle
}

// RestChipText is the "**" chip's words.
const RestChipText = "** the rest"

// MatchChips draws a match: the command line it matches, and its other
// conditions.
func MatchChips(m toolrules.Match) (line, conditions []Chip) {
	switch {
	case m.Command != "":
		line = append(line, Chip{Text: unglob(m.Command), Style: ChipCommand})
	case m.Server != "":
		line = append(line, Chip{Text: unglob(m.Server), Style: ChipCommand})
	}

	if m.Tool != "" {
		line = append(line, tokenChip(m.Tool))
	}

	for _, token := range m.Argv {
		line = append(line, tokenChip(token))
	}

	for _, exclude := range m.ArgvExcludes {
		text, _ := globText(exclude)
		conditions = append(conditions, Chip{Text: "not " + text, Style: ChipExclude})
	}

	keys := make([]string, 0, len(m.Where))
	for k := range m.Where {
		keys = append(keys, k)
	}

	slices.Sort(keys)

	for _, k := range keys {
		conditions = append(conditions, Chip{
			Text: k + " = " + strings.Join(m.Where[k], " | "), Style: ChipCondition,
		})
	}

	if m.EnvFile != "" {
		conditions = append(conditions, Chip{Text: "envfile " + unglob(m.EnvFile), Style: ChipCondition})
	}

	for _, ref := range m.Refs {
		conditions = append(conditions, Chip{Text: "ref " + unglob(ref), Style: ChipCondition})
	}

	if m.Kind != "" {
		conditions = append(conditions, Chip{Text: "kind " + string(m.Kind), Style: ChipCondition})
	}

	return line, conditions
}

// tokenChip is one argv token or name.
func tokenChip(token string) Chip {
	if token == toolrules.ArgvRest {
		return Chip{Text: RestChipText, Style: ChipRest}
	}

	text, glob := globText(token)
	if glob {
		return Chip{Text: text, Style: ChipGlob}
	}

	return Chip{Text: text, Style: ChipLiteral}
}

// unglob is a glob as text, its escapes taken out when it has no pattern
// in it.
func unglob(pattern string) string {
	text, _ := globText(pattern)

	return text
}

// globText reads a glob: whether it has a pattern in it, and if it has
// not, the literal it matches, with the escapes QuoteMeta put in taken out.
// A pattern is shown as it is written.
func globText(pattern string) (string, bool) {
	var b strings.Builder

	escaped := false

	for _, r := range pattern {
		switch {
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true

			continue
		case strings.ContainsRune("*?[{", r):
			return pattern, true
		}

		b.WriteRune(r)
	}

	return b.String(), false
}

// ArgvSelectorChips is a request's command line as the argument selector
// draws it: the command, the first pinned arguments, the "**" that takes the
// rest, and the rest dimmed.
func ArgvSelectorChips(command string, argv []string, pinned int) []Chip {
	pinned = ClampPinned(pinned, argv)

	chips := []Chip{{Text: command, Style: ChipCommand}}

	for _, arg := range argv[:pinned] {
		chips = append(chips, Chip{Text: arg, Style: ChipLiteral})
	}

	chips = append(chips, Chip{Text: RestChipText, Style: ChipRest})

	for _, arg := range argv[pinned:] {
		chips = append(chips, Chip{Text: arg, Style: ChipUnpinned})
	}

	return chips
}

// ClampPinned keeps a pinned count within the arguments.
func ClampPinned(pinned int, argv []string) int {
	return min(max(pinned, 0), len(argv))
}

// PinnedLine says how much of the command line a rule pins.
func PinnedLine(pinned int, argv []string) string {
	pinned = ClampPinned(pinned, argv)

	switch {
	case pinned == 0:
		return "Pins no arguments: any arguments match."
	case pinned == len(argv):
		return "Pins every argument; more may follow."
	default:
		return fmt.Sprintf("Pins %d of %d arguments; the rest may be anything.", pinned, len(argv))
	}
}

// Effect tones, for a rule's pill, and the Tools pages' states.
const (
	ToneGood    = "good"
	ToneBad     = "bad"
	ToneNeutral = "neutral"
	// ToneWarn is something that wants a person: a server's plain
	// Authorization header.
	ToneWarn = "warn"
)

// RulePill is a rule's effect as a pill: its word and its tone.
func RulePill(rule frontend.ToolRule) (text, tone string) {
	switch {
	case rule.Effect == "deny":
		return "deny", ToneBad
	case rule.Effect == "allow":
		return "allow", ToneGood
	case rule.Class != "":
		return rule.Class, ToneNeutral
	default:
		return "no effect", ToneNeutral
	}
}

// RuleExpiryLine is when a rule stops, or empty for a rule that does not.
func RuleExpiryLine(rule frontend.ToolRule, now time.Time) string {
	if rule.Expires == nil {
		return ""
	}

	if !rule.Expires.After(now) {
		return "Expired"
	}

	return "Until " + rule.Expires.Local().Format("Mon 2 Jan 15:04")
}
