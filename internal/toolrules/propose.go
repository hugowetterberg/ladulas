package toolrules

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/gobwas/glob"
)

// DefaultDiscriminatorFields are the argument fields a proposal looks in for
// the operation a combined tool is being asked to perform. A tool such as
// mcp-grafana's alerting_manage_rules does list, get, create, update and
// delete through one tool name selected by a payload field, so a proposal
// that named the tool alone would be far broader than the request the
// operator is looking at.
//
// The list is ordered: the first field the arguments carry is the one used.
var DefaultDiscriminatorFields = []string{"operation", "action", "op", "mode", "method"}

// slugSeparator matches the runs of characters an id slug replaces with a
// single hyphen.
var slugSeparator = regexp.MustCompile(`[^a-z0-9_]+`)

// ProposeOption configures a proposal. The zero configuration derives the id
// from the request, sets no expiry and looks for the operation in
// [DefaultDiscriminatorFields].
type ProposeOption func(*proposal)

// proposal is the resolved proposal configuration.
type proposal struct {
	id             string
	expires        *time.Time
	discriminators []string
	// argvPrefix is how many arguments a command proposal keeps verbatim
	// before [ArgvRest], or -1 to generalise them with [ProposeArgv].
	argvPrefix int
}

// newProposal resolves the options.
func newProposal(opts []ProposeOption) proposal {
	p := proposal{discriminators: DefaultDiscriminatorFields, argvPrefix: -1}

	for _, opt := range opts {
		opt(&p)
	}

	return p
}

// WithProposedID sets the proposed rule's id instead of deriving one from the
// request. Use [Ruleset.UniqueID] to keep a derived id from colliding with,
// and so replacing, a rule that already exists.
func WithProposedID(id string) ProposeOption {
	return func(p *proposal) {
		p.id = id
	}
}

// WithProposedExpiry gives the proposed rule an expiry, which is what the
// TUI's timed allow rule is: an allow rule that stops applying at a wall
// clock time and is then pruned.
func WithProposedExpiry(t time.Time) ProposeOption {
	return func(p *proposal) {
		p.expires = &t
	}
}

// WithDiscriminatorFields replaces [DefaultDiscriminatorFields] for this
// proposal, for a tool that selects its operation through a field docat does
// not know about.
func WithDiscriminatorFields(fields ...string) ProposeOption {
	return func(p *proposal) {
		p.discriminators = fields
	}
}

// WithArgvPrefix makes a command proposal keep the first n arguments
// verbatim and end in [ArgvRest], instead of generalising them with
// [ProposeArgv], and makes the derived id name those n arguments. It is what
// the TUI's argument selector proposes: the operator picks how much of the
// command line the rule pins. An n outside the arguments is clamped to them.
func WithArgvPrefix(n int) ProposeOption {
	return func(p *proposal) {
		p.argvPrefix = max(n, 0)
	}
}

// ProposeAllow proposes an allow rule generalised from the request, for the
// TUI's approve-and-add-a-rule key. Combined with [WithProposedExpiry] it is
// the timed allow rule.
func ProposeAllow(req Request, opts ...ProposeOption) Rule {
	return propose(req, Rule{Effect: EffectAllow}, opts)
}

// ProposeDeny proposes a deny rule generalised from the request, with the
// operator's reason, which travels in the error shown to Claude.
func ProposeDeny(req Request, reason string, opts ...ProposeOption) Rule {
	return propose(req, Rule{Effect: EffectDeny, Reason: reason}, opts)
}

// ProposeClass proposes a classifying rule generalised from the request, for
// the TUI's mark-read-only key. A class rule only describes; whether the
// request is then approved is up to read-only auto-approve.
func ProposeClass(req Request, class Class, opts ...ProposeOption) Rule {
	return propose(req, Rule{Class: class}, opts)
}

// propose fills in the parts of a proposed rule that do not depend on what
// the rule says.
func propose(req Request, r Rule, opts []ProposeOption) Rule {
	p := newProposal(opts)

	r.ID = p.id
	if r.ID == "" {
		r.ID = proposeID(req, p)
	}

	r.Match = proposeMatch(req, p)
	r.Expires = p.expires
	r.Source = SourceOperator

	return r
}

// ProposeMatch generalises a request into the match of a rule the operator is
// about to save, and is what the TUI shows for editing.
//
// A command request yields the command name and a generalised argv, so
// `gh pr view 123` proposes `gh pr view *`. An MCP tool call yields the server
// and tool name, plus a where condition on the operation field when the
// arguments carry one, so a combined tool proposes the half of it that was
// asked for rather than all of it. An MCP request that is not a tool call
// yields a where condition on its method. A secret resolution additionally
// yields its kind, the env file and the exact references the request carried,
// so that the proposal grants a resolution and not a run of the same command
// line.
func ProposeMatch(req Request, opts ...ProposeOption) Match {
	return proposeMatch(req, newProposal(opts))
}

func proposeMatch(req Request, p proposal) Match {
	var m Match

	switch {
	case req.Server != "":
		m.Server = glob.QuoteMeta(req.Server)

		switch {
		case req.Tool != "":
			m.Tool = glob.QuoteMeta(req.Tool)

			if field, value, ok := discriminator(req.Arguments, p.discriminators); ok {
				m.Where = map[string]Values{
					"arguments." + field: {glob.QuoteMeta(value)},
				}
			}
		case req.Method != "":
			// Match has no method field of its own; a where
			// condition addresses the request's own JSON, where
			// the method lives.
			m.Where = map[string]Values{
				"method": {glob.QuoteMeta(req.Method)},
			}
		}
	case req.Command != "":
		if req.Kind == KindSecrets {
			// A resolution grant is the env file, the reference set
			// and the command pattern together, and what it hands
			// over is the secret values rather than a command's
			// output. Naming the kind outright keeps a later edit
			// of the env file glob from quietly turning the rule
			// into one about running the command.
			m.Kind = req.Kind
		}

		m.Command = glob.QuoteMeta(req.Command)

		if p.argvPrefix >= 0 {
			m.Argv = PrefixArgv(req.Argv, p.argvPrefix)
		} else {
			m.Argv = ProposeArgv(req.Argv)
		}

		m.EnvFile = glob.QuoteMeta(req.EnvFile)

		if len(req.Refs) > 0 {
			m.Refs = make([]string, 0, len(req.Refs))

			for _, ref := range req.Refs {
				m.Refs = append(m.Refs, glob.QuoteMeta(ref))
			}
		}
	}

	return m
}

// ProposeArgv generalises a command's arguments into argv pattern tokens.
//
// Leading arguments that carry no digit are kept verbatim, the first
// argument that looks like an identifier becomes [ArgvAny], and the rest
// becomes [ArgvRest]. A flag ends the literal prefix outright, since a rule
// that required the same flags in the same order would be no use: `gh pr
// view 123` proposes `pr view *`, `gh pr merge 42 --squash` proposes
// `pr merge * **`, and `kubectl get pods -n elephant` proposes `get pods **`.
//
// A proposal errs towards the narrow reading, because the operator is about
// to save it and the risk a rule carries is being broader than they meant.
func ProposeArgv(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}

	literal := LiteralArgs(argv)

	out := make([]string, 0, literal+2)

	for _, arg := range argv[:literal] {
		out = append(out, glob.QuoteMeta(arg))
	}

	switch {
	case literal == len(argv) || isFlagArg(argv[literal]):
		out = append(out, ArgvRest)
	default:
		out = append(out, ArgvAny)

		if literal+1 < len(argv) {
			out = append(out, ArgvRest)
		}
	}

	return out
}

// LiteralArgs is how many leading arguments [ProposeArgv] keeps verbatim:
// the arguments before the first flag or the first one holding a digit.
func LiteralArgs(argv []string) int {
	literal := 0

	for literal < len(argv) && isLiteralArg(argv[literal]) {
		literal++
	}

	return literal
}

// PrefixArgv is the argv pattern that pins the first n arguments verbatim and
// lets [ArgvRest] take the rest, so `pr view 123` with n = 2 is `pr view **`.
// An n outside the arguments is clamped to them.
func PrefixArgv(argv []string, n int) []string {
	n = min(max(n, 0), len(argv))

	out := make([]string, 0, n+1)

	for _, arg := range argv[:n] {
		out = append(out, glob.QuoteMeta(arg))
	}

	return append(out, ArgvRest)
}

// isLiteralArg reports whether an argument is kept verbatim in a proposal.
// An argument holding a digit is taken to be an identifier -- a pull request
// number, a pod name, a run id -- and is generalised instead; a subcommand
// name, a path or a flag value that names a thing rather than an instance of
// one is kept.
func isLiteralArg(arg string) bool {
	if arg == "" || isFlagArg(arg) {
		return false
	}

	return !strings.ContainsFunc(arg, unicode.IsDigit)
}

// isFlagArg reports whether an argument is a flag or the -- separator.
func isFlagArg(arg string) bool {
	return strings.HasPrefix(arg, "-")
}

// discriminator returns the first of the given fields the arguments object
// carries as a non-empty string, which is the operation a combined tool is
// being asked to perform. Arguments that are not an object, or that carry
// none of the fields, yield nothing: a proposal is a suggestion, and there is
// nothing to report to the operator that the request itself does not show.
func discriminator(arguments json.RawMessage, fields []string) (string, string, bool) {
	if len(arguments) == 0 {
		return "", "", false
	}

	var object map[string]json.RawMessage

	if err := json.Unmarshal(arguments, &object); err != nil {
		return "", "", false
	}

	for _, field := range fields {
		raw, ok := object[field]
		if !ok {
			continue
		}

		var value string

		if err := json.Unmarshal(raw, &value); err != nil || value == "" {
			continue
		}

		return field, value, true
	}

	return "", "", false
}

// ProposeID derives a readable, stable rule id from the request: the server
// and tool, or the command and the subcommands it was called with, and the
// operation when a where condition names one.
//
// The id is not guaranteed to be free; pass it through [Ruleset.UniqueID]
// before saving, since a rule that reuses an id replaces the rule that has
// it.
func ProposeID(req Request, opts ...ProposeOption) string {
	return proposeID(req, newProposal(opts))
}

func proposeID(req Request, p proposal) string {
	var parts []string

	switch {
	case req.Server != "":
		parts = append(parts, req.Server)

		switch {
		case req.Tool != "":
			parts = append(parts, req.Tool)

			if _, value, ok := discriminator(req.Arguments, p.discriminators); ok {
				parts = append(parts, value)
			}
		case req.Method != "":
			parts = append(parts, req.Method)
		}
	case req.Command != "":
		if req.Kind == KindSecrets || req.EnvFile != "" {
			parts = append(parts, "secrets")
		}

		parts = append(parts, req.Command)

		n := LiteralArgs(req.Argv)
		if p.argvPrefix >= 0 {
			n = min(p.argvPrefix, len(req.Argv))
		}

		parts = append(parts, req.Argv[:n]...)
	}

	slugs := make([]string, 0, len(parts))

	for _, part := range parts {
		if slug := slugify(part); slug != "" {
			slugs = append(slugs, slug)
		}
	}

	if len(slugs) == 0 {
		return "rule"
	}

	return strings.Join(slugs, "-")
}

// MatchID derives an id for a rule from what it matches, the way [ProposeID]
// derives one from a request: the server and the tool, or the command and the
// literal argument tokens before the first glob, with "secrets" in front of a
// rule about env files. A match that names nothing usable gets "rule".
//
// It is what a rule saved with no id is called (decision BC): the name was
// one more thing to ask of the person writing the rule, and what it said was
// already in the match. Like ProposeID it is not guaranteed to be free; pass
// it through [Ruleset.UniqueID].
func MatchID(m Match) string {
	var parts []string

	secrets := m.Kind == KindSecrets || m.EnvFile != "" || len(m.Refs) > 0

	switch {
	case m.Server != "":
		parts = append(parts, m.Server)

		if m.Tool != "" {
			parts = append(parts, m.Tool)
		}

		parts = append(parts, singleWhereValues(m.Where)...)
	case m.Tool != "":
		parts = append(parts, m.Tool)
		parts = append(parts, singleWhereValues(m.Where)...)
	case m.Command != "":
		if secrets {
			parts = append(parts, "secrets")
		}

		parts = append(parts, m.Command)

		for _, tok := range m.Argv {
			if strings.ContainsAny(tok, globMeta) {
				break
			}

			parts = append(parts, tok)
		}
	case secrets:
		parts = append(parts, "secrets")
	}

	slugs := make([]string, 0, len(parts))

	for _, part := range parts {
		if slug := slugify(part); slug != "" {
			slugs = append(slugs, slug)
		}
	}

	if len(slugs) == 0 {
		return "rule"
	}

	return strings.Join(slugs, "-")
}

// globMeta is the characters that make an argv token a pattern rather than
// the argument itself, an escape included.
const globMeta = `*?[]{}\`

// singleWhereValues is the where conditions that pin one value, in the order
// of their paths: the operation a rule about a combined tool was written for,
// which ProposeID names too.
func singleWhereValues(where map[string]Values) []string {
	paths := make([]string, 0, len(where))

	for path, values := range where {
		if len(values) == 1 {
			paths = append(paths, path)
		}
	}

	slices.Sort(paths)

	out := make([]string, 0, len(paths))

	for _, path := range paths {
		out = append(out, where[path][0])
	}

	return out
}

// slugify renders a name as an id fragment: lowercase, letters, digits and
// underscores kept, everything else a single hyphen. Underscores survive
// because MCP tool names are written with them and an id that says
// alerting_manage_rules is easier to recognise than one that does not.
func slugify(s string) string {
	return strings.Trim(slugSeparator.ReplaceAllString(strings.ToLower(s), "-"), "-")
}
