package command

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect"
	"github.com/urfave/cli/v3"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/toolrules"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// `ladulas rules` (decision BC): the tool and secret-resolution rules, which
// ladulasd owns, from the command line. It is docat's `hpc rules` without
// the terminal UI that `ladulas tui` now carries (decision BH). Every verb is
// a control call, so `--on` reaches another trusted machine's list, while
// the writes are refused there: rules are never written over the peer
// channel, since a phone is a trusted machine too.

func rulesCommand() *cli.Command {
	return &cli.Command{
		Name:  "rules",
		Usage: "the rules that answer tool-use and secret-resolution requests",
		Commands: []*cli.Command{
			{
				Name:    "ls",
				Aliases: []string{"list"},
				Usage:   "list the rules, in file order",
				Action:  runRulesList,
			},
			{
				Name:      "show",
				Usage:     "print one rule as JSON",
				ArgsUsage: "<id>",
				Action:    runRulesShow,
			},
			{
				Name:      "set",
				Aliases:   []string{"add"},
				Usage:     "add a rule, or replace the one with this id",
				ArgsUsage: "<id>",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "allow", Usage: "answer a matching request yes"},
					&cli.BoolFlag{Name: "deny", Usage: "answer a matching request no; deny wins over allow"},
					&cli.BoolFlag{Name: "read-only", Usage: "class a matching request read-only rather than deciding it"},
					&cli.StringFlag{
						Name:     "match",
						Usage:    `the match object as JSON, as "rules export" writes it, e.g. '{"kind":"run","argv":["gh","pr","view","**"]}'`,
						Required: true,
					},
					&cli.StringFlag{Name: "reason", Usage: "why the rule exists, shown on the card"},
					&cli.DurationFlag{Name: "for", Usage: "how long an allow rule applies (default: until removed)"},
				},
				Action: runRulesSet,
			},
			{
				Name:      "rm",
				Aliases:   []string{"remove"},
				Usage:     "remove a rule",
				ArgsUsage: "<id>",
				Action:    runRulesRemove,
			},
			{
				Name:      "read-only",
				Usage:     "turn read-only auto-approval on or off",
				ArgsUsage: "<on|off>",
				Action:    runRulesReadOnly,
			},
			{
				Name:  "export",
				Usage: "write the rules and the read-only setting as JSON, as tools.json was",
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "output", Aliases: []string{"o"}, Usage: "write to this file rather than standard output"},
				},
				Action: runRulesExport,
			},
			{
				Name: "import",
				Usage: "put the rules in a JSON file in force, in place of every rule " +
					"and the read-only setting unless --merge",
				ArgsUsage: "<file|->",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: "merge", Usage: "add to the rules, replacing those with the same ids, and leave the setting alone"},
				},
				Action: runRulesImport,
			},
		},
	}
}

func runRulesList(ctx context.Context, cmd *cli.Command) error {
	resp, err := controlClient(cmd).Control().ToolRules(ctx,
		connect.NewRequest(&ladulasv1.ToolRulesRequest{}))
	if err != nil {
		return fmt.Errorf("list the rules: %w", err)
	}

	return printRules(os.Stdout, resp.Msg, time.Now())
}

func printRules(out io.Writer, rules *ladulasv1.ToolRulesResponse, now time.Time) error {
	state := "off"
	if rules.GetReadOnlyAutoApprove() {
		state = "on"
	}

	_, _ = fmt.Fprintf(out, "%s; read-only auto-approval is %s\n", rules.GetPath(), state)

	if !rules.GetLoaded() {
		_, _ = fmt.Fprintln(out, "the store is sealed, so no rules are loaded")
	}

	if problems := rules.GetProblems(); len(problems) > 0 {
		_, _ = fmt.Fprintln(out, "not believed, and no rule allows anything until these are gone:")

		for _, p := range problems {
			_, _ = fmt.Fprintf(out, "  %s\n", p)
		}
	}

	if len(rules.GetRules()) == 0 {
		_, _ = fmt.Fprintln(out, "no rules")

		return nil
	}

	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(w, "ID\tDOES\tMATCH\tEXPIRES\tREASON")

	for _, rule := range rules.GetRules() {
		does := rule.GetEffect()
		if does == "" {
			does = rule.GetClass()
		}

		expires := ""
		if rule.GetExpires() != nil {
			at := rule.GetExpires().AsTime()
			expires = at.Local().Format(time.DateTime)

			if !at.After(now) {
				expires += " (expired)"
			}
		}

		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", rule.GetId(), does,
			compactJSON(rule.GetMatchJson()), expires, rule.GetReason())
	}

	return w.Flush()
}

// compactJSON puts a match on one line for the table; a match that does not
// parse is shown as it is.
func compactJSON(raw string) string {
	var buf bytes.Buffer

	if err := json.Compact(&buf, []byte(raw)); err != nil {
		return raw
	}

	return buf.String()
}

func runRulesShow(ctx context.Context, cmd *cli.Command) error {
	id, err := oneArg(cmd, "ladulas rules show <id>")
	if err != nil {
		return err
	}

	resp, err := controlClient(cmd).Control().ToolRules(ctx,
		connect.NewRequest(&ladulasv1.ToolRulesRequest{}))
	if err != nil {
		return fmt.Errorf("read the rules: %w", err)
	}

	for _, rule := range resp.Msg.GetRules() {
		if rule.GetId() != id {
			continue
		}

		shown, err := ruleJSON(rule)
		if err != nil {
			return err
		}

		fmt.Println(shown)

		return nil
	}

	return fmt.Errorf("no rule is called %q", id)
}

// ruleJSON is a rule as `rules export` writes it.
func ruleJSON(rule *ladulasv1.ToolRule) (string, error) {
	doc := map[string]any{"id": rule.GetId()}

	if rule.GetMatchJson() != "" {
		doc["match"] = json.RawMessage(rule.GetMatchJson())
	}

	if rule.GetEffect() != "" {
		doc["effect"] = rule.GetEffect()
	}

	if rule.GetClass() != "" {
		doc["class"] = rule.GetClass()
	}

	if rule.GetReason() != "" {
		doc["reason"] = rule.GetReason()
	}

	if rule.GetExpires() != nil {
		doc["expires"] = rule.GetExpires().AsTime().Format(time.RFC3339)
	}

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", fmt.Errorf("format the rule: %w", err)
	}

	return string(out), nil
}

// ruleFromFlags builds the rule `rules set` saves; the daemon validates the
// rest, as it does for the desktop and the terminal.
func ruleFromFlags(cmd *cli.Command, id string, now time.Time) (*ladulasv1.ToolRule, error) {
	rule := &ladulasv1.ToolRule{
		Id:     id,
		Reason: cmd.String("reason"),
	}

	chosen := 0

	if cmd.Bool("allow") {
		rule.Effect = "allow"
		chosen++
	}

	if cmd.Bool("deny") {
		rule.Effect = "deny"
		chosen++
	}

	if cmd.Bool("read-only") {
		rule.Class = "read-only"
		chosen++
	}

	if chosen != 1 {
		return nil, errors.New("say what the rule does with exactly one of --allow, --deny and --read-only")
	}

	match := strings.TrimSpace(cmd.String("match"))
	if !json.Valid([]byte(match)) {
		return nil, errors.New("--match is not JSON")
	}

	rule.MatchJson = match

	if d := cmd.Duration("for"); d != 0 {
		if rule.GetEffect() != "allow" {
			return nil, errors.New("--for limits an allow rule; a deny or a class stays until removed")
		}

		if d < 0 {
			return nil, errors.New("--for must be positive")
		}

		rule.Expires = timestamppb.New(now.Add(d))
	}

	return rule, nil
}

func runRulesSet(ctx context.Context, cmd *cli.Command) error {
	id, err := oneArg(cmd, "ladulas rules set <id> --allow|--deny|--read-only --match <json>")
	if err != nil {
		return err
	}

	rule, err := ruleFromFlags(cmd, id, time.Now())
	if err != nil {
		return err
	}

	resp, err := controlClient(cmd).Control().SaveToolRule(ctx,
		connect.NewRequest(&ladulasv1.SaveToolRuleRequest{Rule: rule}))
	if err != nil {
		return fmt.Errorf("save the rule: %w", err)
	}

	return printRules(os.Stdout, resp.Msg, time.Now())
}

func runRulesRemove(ctx context.Context, cmd *cli.Command) error {
	id, err := oneArg(cmd, "ladulas rules rm <id>")
	if err != nil {
		return err
	}

	resp, err := controlClient(cmd).Control().DeleteToolRule(ctx,
		connect.NewRequest(&ladulasv1.DeleteToolRuleRequest{Id: id}))
	if err != nil {
		return fmt.Errorf("remove the rule: %w", err)
	}

	return printRules(os.Stdout, resp.Msg, time.Now())
}

func runRulesReadOnly(ctx context.Context, cmd *cli.Command) error {
	state, err := oneArg(cmd, "ladulas rules read-only <on|off>")
	if err != nil {
		return err
	}

	var enabled bool

	switch state {
	case "on":
		enabled = true
	case "off":
	default:
		return fmt.Errorf("read-only takes on or off, not %q", state)
	}

	resp, err := controlClient(cmd).Control().SetReadOnlyAutoApprove(ctx,
		connect.NewRequest(&ladulasv1.SetReadOnlyAutoApproveRequest{Enabled: enabled}))
	if err != nil {
		return fmt.Errorf("set read-only auto-approval: %w", err)
	}

	return printRules(os.Stdout, resp.Msg, time.Now())
}

// runRulesExport writes the rules as the document `rules import` reads, which
// is how they are edited by hand now that they are signed rows rather than a
// file (decision BP): export, edit, import.
func runRulesExport(ctx context.Context, cmd *cli.Command) error {
	resp, err := controlClient(cmd).Control().ToolRules(ctx,
		connect.NewRequest(&ladulasv1.ToolRulesRequest{}))
	if err != nil {
		return fmt.Errorf("read the rules: %w", err)
	}

	if !resp.Msg.GetLoaded() {
		return errors.New("the store is sealed, so no rules are loaded; unlock it first")
	}

	doc := toolrules.Document{ReadOnlyAutoApprove: resp.Msg.GetReadOnlyAutoApprove()}

	for _, wire := range resp.Msg.GetRules() {
		rule, err := ruleFromResponse(wire)
		if err != nil {
			return err
		}

		doc.Rules = append(doc.Rules, rule)
	}

	data, err := doc.Encode()
	if err != nil {
		return err
	}

	if path := cmd.String("output"); path != "" {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}

		return nil
	}

	_, err = os.Stdout.Write(data)

	return err
}

func ruleFromResponse(wire *ladulasv1.ToolRule) (toolrules.Rule, error) {
	rule := toolrules.Rule{
		ID:     wire.GetId(),
		Class:  toolrules.Class(wire.GetClass()),
		Effect: toolrules.Effect(wire.GetEffect()),
		Reason: wire.GetReason(),
	}

	if match := wire.GetMatchJson(); match != "" {
		if err := json.Unmarshal([]byte(match), &rule.Match); err != nil {
			return toolrules.Rule{}, fmt.Errorf("rule %s: read its match: %w", wire.GetId(), err)
		}
	}

	if wire.GetExpires() != nil {
		at := wire.GetExpires().AsTime()
		rule.Expires = &at
	}

	return rule, nil
}

// runRulesImport sends a rule document to the daemon, which checks it and
// writes it in one transaction. Like every rule write it is not a decided
// request: a rule written here is written, as one saved from a card is.
func runRulesImport(ctx context.Context, cmd *cli.Command) error {
	path, err := oneArg(cmd, "ladulas rules import <file|->")
	if err != nil {
		return err
	}

	var data []byte

	if path == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(path) //nolint:gosec // the file the person named
	}

	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	// Checked here too, so that a typo is reported against the file before
	// the daemon is asked anything.
	if _, err := toolrules.ParseDocument(data, path); err != nil {
		return err
	}

	resp, err := controlClient(cmd).Control().ImportToolRules(ctx,
		connect.NewRequest(&ladulasv1.ImportToolRulesRequest{
			DocumentJson: string(data),
			Merge:        cmd.Bool("merge"),
		}))
	if err != nil {
		return fmt.Errorf("import the rules: %w", err)
	}

	return printRules(os.Stdout, resp.Msg, time.Now())
}
