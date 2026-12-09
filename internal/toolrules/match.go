package toolrules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/gobwas/glob"
)

// ArgvRest is the argv pattern token that matches zero or more remaining
// arguments. It may only appear as the last token.
const ArgvRest = "**"

// ArgvAny is the argv pattern token that matches exactly one argument. It is
// what [ProposeArgv] puts in place of an argument that looks like an
// identifier.
const ArgvAny = "*"

// globCache holds the compiled patterns. Rule globs are compiled once and
// then matched against every request, and the set of patterns is bounded by
// the operator's rule file.
var globCache sync.Map // string -> compiled

// compiled is a glob cache entry. A pattern that does not compile is cached
// too, so a broken rule is not recompiled per request.
type compiled struct {
	pattern *glob.Pattern
	err     error
}

// compile compiles a glob with no separator character, so that * matches
// anything within a single name or argument.
func compile(pattern string) (*glob.Pattern, error) {
	if cached, ok := globCache.Load(pattern); ok {
		if e, ok := cached.(compiled); ok {
			return e.pattern, e.err
		}
	}

	g, err := glob.Compile(pattern)
	if err != nil {
		err = fmt.Errorf("compile glob %q: %w", pattern, err)
	}

	globCache.Store(pattern, compiled{pattern: g, err: err})

	return g, err
}

// MatchName reports whether name matches pattern, a glob over a single name
// with no separator character, so that * matches anything within the name.
// An empty pattern is not a condition and matches.
func MatchName(pattern, name string) (bool, error) {
	if pattern == "" {
		return true, nil
	}

	g, err := compile(pattern)
	if err != nil {
		return false, err
	}

	return g.Match(name), nil
}

// MatchArgv reports whether argv matches the pattern tokens. Each pattern
// token is a glob over one argument; [ArgvRest] matches zero or more
// remaining arguments and may only appear last. An empty pattern list is not
// a condition and matches.
//
// Without a trailing [ArgvRest] the lengths have to agree, so that
// ["pr", "view"] does not match `pr view --json title`.
func MatchArgv(patterns, argv []string) (bool, error) {
	if len(patterns) == 0 {
		return true, nil
	}

	for i, pattern := range patterns {
		if pattern == ArgvRest {
			if i != len(patterns)-1 {
				return false, fmt.Errorf(
					"argv pattern has %s before the last token", ArgvRest)
			}

			return true, nil
		}

		if i >= len(argv) {
			return false, nil
		}

		g, err := compile(pattern)
		if err != nil {
			return false, err
		}

		if !g.Match(argv[i]) {
			return false, nil
		}
	}

	return len(argv) == len(patterns), nil
}

// ExcludedArgv reports whether any argument matches any of the exclude
// globs, in which case the rule does not match.
//
// The excludes are what make "read-only gh api" expressible: `gh api`
// defaults to GET unless a method flag or a field flag is present, and field
// flags silently turn the request into a POST.
func ExcludedArgv(excludes, argv []string) (bool, error) {
	for _, exclude := range excludes {
		g, err := compile(exclude)
		if err != nil {
			return false, err
		}

		for _, arg := range argv {
			if g.Match(arg) {
				return true, nil
			}
		}
	}

	return false, nil
}

// MatchRefs reports whether every one of the request's secret references is
// covered by one of the patterns. All of them have to be covered: a rule that
// auto-approves a resolution must not be satisfied by an env file that has
// grown a reference the operator never saw.
//
// An empty pattern list is not a condition and matches.
func MatchRefs(patterns, refs []string) (bool, error) {
	if len(patterns) == 0 {
		return true, nil
	}

	for _, ref := range refs {
		covered := false

		for _, pattern := range patterns {
			g, err := compile(pattern)
			if err != nil {
				return false, err
			}

			if g.Match(ref) {
				covered = true

				break
			}
		}

		if !covered {
			return false, nil
		}
	}

	return true, nil
}

// MatchWhere reports whether the request satisfies every where condition.
// Paths are dotted, and arguments.operation addresses the tool call's
// arguments object. Every top-level field of the request is addressable the
// same way, so `method` selects the JSON-RPC method of an MCP request and
// `argv.0` the first argument of a command run.
//
// A condition holds when the value at the path matches any of the condition's
// globs, and all conditions have to hold. A path that resolves to nothing, to
// null, or to an object never satisfies a condition. A path that resolves to
// an array is satisfied only when every one of its elements is, and an empty
// array never is. Numbers and booleans are matched against their JSON text.
func MatchWhere(where map[string]Values, req Request) (bool, error) {
	if len(where) == 0 {
		return true, nil
	}

	doc, err := requestDocument(req)
	if err != nil {
		return false, err
	}

	for path, values := range where {
		value, ok := lookupPath(doc, path)
		if !ok {
			return false, nil
		}

		matched, err := matchValue(values, value)
		if err != nil {
			return false, fmt.Errorf("where %s: %w", path, err)
		}

		if !matched {
			return false, nil
		}
	}

	return true, nil
}

// requestDocument renders the request as the generic JSON document where
// conditions address into. Going through the request's own JSON encoding is
// what makes `arguments.operation` and `method` mean the same thing in a rule
// file as they do on the wire.
func requestDocument(req Request) (map[string]any, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("render request for where matching: %w", err)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var doc map[string]any

	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("read request for where matching: %w", err)
	}

	return doc, nil
}

// lookupPath walks a dotted path into a decoded JSON document. A numeric
// segment indexes an array.
func lookupPath(doc any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}

	current := doc

	for _, segment := range strings.Split(path, ".") {
		switch node := current.(type) {
		case map[string]any:
			next, ok := node[segment]
			if !ok {
				return nil, false
			}

			current = next
		case []any:
			i, err := strconv.Atoi(segment)
			if err != nil || i < 0 || i >= len(node) {
				return nil, false
			}

			current = node[i]
		default:
			return nil, false
		}
	}

	if current == nil {
		return nil, false
	}

	return current, true
}

// matchValue reports whether the value at a where path satisfies the
// condition's globs.
//
// An array satisfies the condition only when every one of its elements does,
// and an empty array never does. The request is written by the CPC, so a
// condition satisfied by one element out of several is a condition the caller
// can meet by naming an approved value alongside the one it wants: arguments
// of {"operation": ["list", "delete"]} would be classified as the read-only
// half of a combined tool, auto-approved, and recorded in the audit log as
// read-only. This is the reading [MatchRefs] already takes of a resolution's
// references, for the same reason.
func matchValue(values Values, value any) (bool, error) {
	if list, ok := value.([]any); ok {
		if len(list) == 0 {
			return false, nil
		}

		for _, element := range list {
			matched, err := matchValue(values, element)
			if err != nil {
				return false, err
			}

			if !matched {
				return false, nil
			}
		}

		return true, nil
	}

	text, ok := scalarText(value)
	if !ok {
		return false, nil
	}

	for _, pattern := range values {
		g, err := compile(pattern)
		if err != nil {
			return false, err
		}

		if g.Match(text) {
			return true, nil
		}
	}

	return false, nil
}

// scalarText renders a JSON scalar as the text a glob is matched against. An
// object is not a scalar and cannot satisfy a condition.
func scalarText(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	default:
		return "", false
	}
}

// Matches reports whether the match's conditions all hold for the request.
//
// A name condition requires the request to carry that name, so a rule with
// `tool: "*"` does not match a request that has no tool, and an argv
// condition only applies to a request that names a command. That keeps a rule
// written for one kind of request from reaching another kind whose
// corresponding field happens to be empty.
//
// That is not enough on its own, because a secret resolution carries the same
// command and argv as the `docat run` invocation it belongs to, so
// [Match.AppliesTo] decides which kinds the match can reach at all before any
// condition is looked at.
func (m Match) Matches(req Request) (bool, error) {
	if !m.AppliesTo(req.Kind) {
		return false, nil
	}

	names := [...]struct {
		pattern string
		name    string
	}{
		{pattern: m.Command, name: req.Command},
		{pattern: m.Server, name: req.Server},
		{pattern: m.Tool, name: req.Tool},
		{pattern: m.EnvFile, name: req.EnvFile},
	}

	for _, n := range names {
		if n.pattern == "" {
			continue
		}

		if n.name == "" {
			return false, nil
		}

		matched, err := MatchName(n.pattern, n.name)
		if err != nil {
			return false, err
		}

		if !matched {
			return false, nil
		}
	}

	if len(m.Argv) > 0 || len(m.ArgvExcludes) > 0 {
		if req.Command == "" {
			return false, nil
		}

		excluded, err := ExcludedArgv(m.ArgvExcludes, req.Argv)
		if err != nil {
			return false, err
		}

		if excluded {
			return false, nil
		}

		matched, err := MatchArgv(m.Argv, req.Argv)
		if err != nil {
			return false, err
		}

		if !matched {
			return false, nil
		}
	}

	if len(m.Refs) > 0 {
		if len(req.Refs) == 0 {
			return false, nil
		}

		covered, err := MatchRefs(m.Refs, req.Refs)
		if err != nil {
			return false, err
		}

		if !covered {
			return false, nil
		}
	}

	return MatchWhere(m.Where, req)
}

// AppliesTo reports whether the match can reach a request of the given kind
// at all.
//
// A match that names [Match.Kind] applies to that kind and no other. A match
// that does not is read as narrowly as the fields it names allow: one that
// names a command line and nothing about an env file or its references
// applies to command runs only, since a secret resolution carries the command
// line of the `docat run` invocation it belongs to and would otherwise be
// decided by every rule written about running that command.
//
// The two are different grants and the difference is not cosmetic. An
// approved run executes on the HPC and Claude sees its output; an approved
// resolution hands the CPC the secret values themselves. A resolution grant
// is the env file, the reference set and the command pattern together, so a
// rule that names none of the first two is not one.
//
// Everything else applies to every kind. A match naming a server or a tool
// already cannot reach a run or a resolution, which carry neither, and a
// match that addresses the request's JSON through `where` alone is the
// operator writing about the wire shape directly; `kind` is there to say
// which requests they meant.
func (m Match) AppliesTo(kind Kind) bool {
	if m.Kind != "" {
		return m.Kind == kind
	}

	if m.namesCommandLineOnly() {
		return kind == KindRun
	}

	return true
}

// namesCommandLineOnly reports whether the match says something about a
// command line and nothing about a secret resolution's env file or
// references.
func (m Match) namesCommandLineOnly() bool {
	if m.EnvFile != "" || len(m.Refs) > 0 {
		return false
	}

	return m.Command != "" || len(m.Argv) > 0 || len(m.ArgvExcludes) > 0
}

// ValidatePatterns reports the first glob in the match that does not
// compile, naming the field it is in.
//
// Nothing else calls it: a rule file is loaded without it, because a glob
// that only fails when it is matched is documented to fail the whole
// evaluation rather than be skipped, and moving that failure to load time
// would turn one broken rule into an HPC that will not start. The rule
// editor calls it because there the operator is sitting in front of the
// pattern they just wrote, which is the one moment the failure is cheap.
func (m Match) ValidatePatterns() error {
	named := [...]struct {
		field   string
		pattern string
	}{
		{field: "command", pattern: m.Command},
		{field: "server", pattern: m.Server},
		{field: "tool", pattern: m.Tool},
		{field: "envfile", pattern: m.EnvFile},
	}

	for _, n := range named {
		if n.pattern == "" {
			continue
		}

		if _, err := compile(n.pattern); err != nil {
			return fmt.Errorf("%s: %w", n.field, err)
		}
	}

	lists := [...]struct {
		field    string
		patterns []string
	}{
		{field: "argv", patterns: m.Argv},
		{field: "argv_excludes", patterns: m.ArgvExcludes},
		{field: "refs", patterns: m.Refs},
	}

	for _, l := range lists {
		for i, pattern := range l.patterns {
			if l.field == "argv" && pattern == ArgvRest {
				continue
			}

			if _, err := compile(pattern); err != nil {
				return fmt.Errorf("%s %d: %w", l.field, i+1, err)
			}
		}
	}

	for path, values := range m.Where {
		for _, pattern := range values {
			if _, err := compile(pattern); err != nil {
				return fmt.Errorf("where %s: %w", path, err)
			}
		}
	}

	return nil
}
