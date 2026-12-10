package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/urfave/cli/v3"
)

// cliActor is how changes made with the CLI appear in the rule history.
const cliActor = "cli"

func rulesCommand() *cli.Command {
	return &cli.Command{
		Name:  "rules",
		Usage: "manage ignore and demotion rules and large-file approvals",
		Description: "Rules use gitignore syntax and are matched against paths relative to a\n" +
			"project's root. They sit in three tiers: global (no --folder), one parent\n" +
			"folder (--folder), and one project (--folder and --project). A later tier\n" +
			"overrides an earlier one. --folder takes the parent folder's shared ID or\n" +
			"its local path.\n\n" +
			"Rules replicate to every peer. Every change, made here or on a peer, is\n" +
			"recorded in a history, and 'ladulas sync rules undo' undoes one.\n\n" +
			"A file larger than the large-file limit is synced only when an approval\n" +
			"in its project matches it; 'ladulas sync rules pending' lists those waiting.\n\n" +
			"Every rule is a person's or an agent's. An agent cannot edit, move or\n" +
			"delete a person's ignore rule, and no rule an agent adds re-includes what\n" +
			"one ignores. This command is a person on a trusted machine and the agent\n" +
			"on an agent machine; 'ladulas sync rules protect' makes a rule a person's.",
		Commands: []*cli.Command{
			rulesListCommand(),
			rulesAddCommand(),
			rulesApproveCommand(),
			rulesEditCommand(),
			rulesPromoteCommand(),
			rulesRemoveCommand(),
			rulesProtectCommand(),
			rulesHistoryCommand(),
			rulesUndoCommand(),
			rulesPendingCommand(),
		},
	}
}

func scopeFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:  "folder",
			Usage: "parent folder, by shared ID or local path",
		},
		&cli.StringFlag{
			Name:  projectFlag,
			Usage: "project name within --folder",
		},
	}
}

func kindFlag(def string) cli.Flag {
	return &cli.StringFlag{
		Name:  "kind",
		Usage: "ignore, demote or approve",
		Value: def,
	}
}

// The rule kinds as they are named on the command line.
const (
	kindIgnore  = "ignore"
	kindDemote  = "demote"
	kindApprove = "approve"
)

func parseKind(s string) (localv1.RuleKind, error) {
	switch s {
	case "":
		return localv1.RuleKind_RULE_KIND_UNSPECIFIED, nil
	case kindIgnore:
		return localv1.RuleKind_RULE_KIND_IGNORE, nil
	case kindDemote:
		return localv1.RuleKind_RULE_KIND_DEMOTE, nil
	case kindApprove:
		return localv1.RuleKind_RULE_KIND_APPROVE, nil
	default:
		return 0, fmt.Errorf("unknown rule kind %q: use ignore, demote or approve", s)
	}
}

func kindName(k localv1.RuleKind) string {
	switch k {
	case localv1.RuleKind_RULE_KIND_IGNORE:
		return kindIgnore
	case localv1.RuleKind_RULE_KIND_DEMOTE:
		return kindDemote
	case localv1.RuleKind_RULE_KIND_APPROVE:
		return kindApprove
	case localv1.RuleKind_RULE_KIND_UNSPECIFIED:
		fallthrough
	default:
		return "?"
	}
}

func tierName(t localv1.RuleTier) string {
	switch t {
	case localv1.RuleTier_RULE_TIER_GLOBAL:
		return "global"
	case localv1.RuleTier_RULE_TIER_PARENT:
		return "parent"
	case localv1.RuleTier_RULE_TIER_PROJECT:
		return "project"
	case localv1.RuleTier_RULE_TIER_UNSPECIFIED:
		fallthrough
	default:
		return "?"
	}
}

// scopeFromFlags derives the tier from the flags given.
func scopeFromFlags(cmd *cli.Command) (*localv1.RuleScope, error) {
	folder, project := cmd.String("folder"), cmd.String(projectFlag)

	switch {
	case folder == "" && project != "":
		return nil, errors.New("--project needs --folder")
	case folder == "":
		return &localv1.RuleScope{Tier: localv1.RuleTier_RULE_TIER_GLOBAL}, nil
	case project == "":
		return &localv1.RuleScope{Tier: localv1.RuleTier_RULE_TIER_PARENT, Folder: folder}, nil
	default:
		return &localv1.RuleScope{
			Tier: localv1.RuleTier_RULE_TIER_PROJECT, Folder: folder, Project: project,
		}, nil
	}
}

func rulesListCommand() *cli.Command {
	return &cli.Command{
		Name:  listCommand,
		Usage: "list rules; with --folder or --project, those that apply there",
		Flags: append(scopeFlags(), kindFlag("")),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			kind, err := parseKind(cmd.String("kind"))
			if err != nil {
				return err
			}

			req := localv1.ListRulesRequest{Kind: kind}

			if cmd.String("folder") != "" || cmd.String(projectFlag) != "" {
				req.AppliesTo, err = scopeFromFlags(cmd)
				if err != nil {
					return err
				}
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Rules.ListRules(ctx, &req)
			if err != nil {
				return fmt.Errorf("list rules: %w", err)
			}

			return writeRules(cmd.Root().Writer, res.GetRules())
		},
	}
}

func writeRules(w io.Writer, rs []*localv1.Rule) error {
	if len(rs) == 0 {
		_, err := fmt.Fprintln(w, "No rules.")

		return writeErr(err)
	}

	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(tw, "ID\tKIND\tTIER\tFOLDER\tPROJECT\tPATTERN\tOWNER\tMODIFIED")

	for _, r := range rs {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s by %s\n",
			shortRuleID(r.GetId()), kindName(r.GetKind()), tierName(r.GetTier()),
			orDash(r.GetFolderId()), orDash(r.GetProject()), r.GetPattern(),
			ownerName(r.GetOwner()),
			r.GetModified().AsTime().Local().Format(time.DateTime),
			shortID(r.GetModifiedBy()))
	}

	return writeErr(tw.Flush())
}

func ownerName(o localv1.RuleOwner) string {
	switch o {
	case localv1.RuleOwner_RULE_OWNER_PERSON:
		return "person"
	case localv1.RuleOwner_RULE_OWNER_AGENT:
		return "agent"
	case localv1.RuleOwner_RULE_OWNER_UNSPECIFIED:
		fallthrough
	default:
		return "-"
	}
}

func writeErr(err error) error {
	if err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// shortRuleIDLength is how much of a rule ID is shown; every command
// that takes an ID accepts a unique prefix.
const shortRuleIDLength = 8

func shortRuleID(id string) string {
	return id[:min(shortRuleIDLength, len(id))]
}

func addRule(ctx context.Context, cmd *cli.Command, kind localv1.RuleKind) error {
	if cmd.Args().Len() != 1 {
		return errors.New("give one pattern")
	}

	scope, err := scopeFromFlags(cmd)
	if err != nil {
		return err
	}

	c, err := clients(cmd)
	if err != nil {
		return err
	}

	res, err := c.Rules.AddRule(ctx, &localv1.AddRuleRequest{
		Kind:    kind,
		Scope:   scope,
		Pattern: cmd.Args().First(),
		Actor:   cliActor,
	})
	if err != nil {
		return fmt.Errorf("add rule: %w", err)
	}

	_, err = fmt.Fprintf(cmd.Root().Writer, "Added %s rule %s, %s.\n",
		kindName(res.GetRule().GetKind()), shortRuleID(res.GetRule().GetId()),
		ownerPhrase(res.GetRule().GetOwner()))
	if err != nil {
		return writeErr(err)
	}

	if !cmd.Bool(protectFlag) || res.GetRule().GetOwner() == localv1.RuleOwner_RULE_OWNER_PERSON {
		return nil
	}

	return protectRule(ctx, cmd, c, res.GetRule().GetId())
}

// protectFlag asks for the rule added to be made a person's.
const protectFlag = "protect"

func ownerPhrase(o localv1.RuleOwner) string {
	switch o {
	case localv1.RuleOwner_RULE_OWNER_PERSON:
		return "a person's"
	case localv1.RuleOwner_RULE_OWNER_AGENT:
		return "the agent's"
	case localv1.RuleOwner_RULE_OWNER_UNSPECIFIED:
		fallthrough
	default:
		return "nobody's"
	}
}

func protectRule(ctx context.Context, cmd *cli.Command, c localapi.Clients, id string) error {
	res, err := c.Rules.ProtectRule(ctx, &localv1.ProtectRuleRequest{Id: id, Actor: cliActor})
	if err != nil {
		return fmt.Errorf("protect rule: %w", err)
	}

	_, err = fmt.Fprintf(cmd.Root().Writer, "Rule %s is a person's.\n", shortRuleID(res.GetRule().GetId()))

	return writeErr(err)
}

func rulesProtectCommand() *cli.Command {
	return &cli.Command{
		Name:      protectFlag,
		Usage:     "make a rule a person's, which no agent can change or undo",
		ArgsUsage: idArgs,
		Description: "On a trusted machine this command is a person, and the rule becomes\n" +
			"theirs at once. On an agent machine it is the agent, so it asks a trusted\n" +
			"machine, where a person approves on a card, and waits for the answer.\n" +
			"A person's ignore rule cannot be edited, moved or deleted by an agent,\n" +
			"and no rule an agent adds re-includes what it ignores.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errors.New("give a rule ID")
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			return protectRule(ctx, cmd, c, cmd.Args().First())
		},
	}
}

func rulesAddCommand() *cli.Command {
	return &cli.Command{
		Name:      addCommand,
		Usage:     "add a rule at the end of its tier",
		ArgsUsage: "<pattern>",
		Flags: append(scopeFlags(), kindFlag(kindIgnore), &cli.BoolFlag{
			Name:  protectFlag,
			Usage: "make the rule a person's; on an agent machine, by asking a trusted one",
		}),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			kind, err := parseKind(cmd.String("kind"))
			if err != nil {
				return err
			}

			if kind == localv1.RuleKind_RULE_KIND_UNSPECIFIED {
				return errors.New("give a rule kind")
			}

			return addRule(ctx, cmd, kind)
		},
	}
}

func rulesApproveCommand() *cli.Command {
	return &cli.Command{
		Name:      "approve",
		Usage:     "approve large files in a project for syncing",
		ArgsUsage: "<pattern>",
		Description: "The pattern is an exact path or something like 'data/*.parquet'; it\n" +
			"covers later versions of the files and new files that match.",
		Flags: scopeFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.String("folder") == "" || cmd.String(projectFlag) == "" {
				return errors.New("an approval needs --folder and --project")
			}

			return addRule(ctx, cmd, localv1.RuleKind_RULE_KIND_APPROVE)
		},
	}
}

func rulesEditCommand() *cli.Command {
	return &cli.Command{
		Name:      "edit",
		Usage:     "change a rule's pattern",
		ArgsUsage: "<id> <pattern>",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 2 {
				return errors.New("give a rule ID and a pattern")
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Rules.UpdateRule(ctx, &localv1.UpdateRuleRequest{
				Id:      cmd.Args().Get(0),
				Pattern: cmd.Args().Get(1),
				Actor:   cliActor,
			})
			if err != nil {
				return fmt.Errorf("edit rule: %w", err)
			}

			_, err = fmt.Fprintf(cmd.Root().Writer, "Changed rule %s to %s.\n",
				shortRuleID(res.GetRule().GetId()), res.GetRule().GetPattern())

			return writeErr(err)
		},
	}
}

func rulesPromoteCommand() *cli.Command {
	return &cli.Command{
		Name:      "promote",
		Usage:     "move a rule to a broader tier",
		ArgsUsage: "<id> --to folder|global",
		Description: "A project rule moves to its parent folder or to global, a parent folder\n" +
			"rule to global. The rule keeps its ID, kind and pattern, and goes to the\n" +
			"end of its new scope, where it takes precedence over the rules already\n" +
			"there. The move is recorded as an edit, which 'ladulas sync rules undo' undoes.",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     "to",
				Usage:    "the tier to move the rule to: folder or global",
				Required: true,
			},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errors.New("give a rule ID")
			}

			tier, err := parsePromoteTier(cmd.String("to"))
			if err != nil {
				return err
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Rules.PromoteRule(ctx, &localv1.PromoteRuleRequest{
				Id:    cmd.Args().First(),
				Tier:  tier,
				Actor: cliActor,
			})
			if err != nil {
				return fmt.Errorf("promote rule: %w", err)
			}

			r := res.GetRule()

			_, err = fmt.Fprintf(cmd.Root().Writer, "Moved rule %s to the %s tier.\n",
				shortRuleID(r.GetId()), tierName(r.GetTier()))

			return writeErr(err)
		},
	}
}

// The tiers 'rules promote --to' takes.
const (
	promoteToFolder = "folder"
	promoteToParent = "parent"
	promoteToGlobal = "global"
)

// parsePromoteTier reads the tier 'rules promote --to' names. "parent" is
// accepted too, as 'rules list' calls the folder tier that.
func parsePromoteTier(s string) (localv1.RuleTier, error) {
	switch s {
	case promoteToFolder, promoteToParent:
		return localv1.RuleTier_RULE_TIER_PARENT, nil
	case promoteToGlobal:
		return localv1.RuleTier_RULE_TIER_GLOBAL, nil
	default:
		return 0, fmt.Errorf("unknown tier %q: use folder or global", s)
	}
}

func rulesRemoveCommand() *cli.Command {
	return &cli.Command{
		Name:      "rm",
		Usage:     "delete a rule",
		ArgsUsage: idArgs,
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errors.New("give a rule ID")
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			_, err = c.Rules.DeleteRule(ctx, &localv1.DeleteRuleRequest{
				Id:    cmd.Args().First(),
				Actor: cliActor,
			})
			if err != nil {
				return fmt.Errorf("delete rule: %w", err)
			}

			_, err = fmt.Fprintln(cmd.Root().Writer, "Deleted.")

			return writeErr(err)
		},
	}
}

func rulesHistoryCommand() *cli.Command {
	return &cli.Command{
		Name:  "history",
		Usage: "list changes to rules and approvals, newest first",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "rule", Usage: "only changes to this rule (full ID)"},
			&cli.IntFlag{Name: limitFlag, Usage: "at most this many", Value: 50},
		},
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Rules.ListRuleHistory(ctx, &localv1.ListRuleHistoryRequest{
				RuleId: cmd.String("rule"),
				Limit:  int32(min(cmd.Int(limitFlag), 10000)), //nolint:gosec // bounded
			})
			if err != nil {
				return fmt.Errorf("list rule history: %w", err)
			}

			return writeRuleHistory(cmd.Root().Writer, res.GetChanges())
		},
	}
}

func writeRuleHistory(w io.Writer, cs []*localv1.RuleChange) error {
	if len(cs) == 0 {
		_, err := fmt.Fprintln(w, "No changes.")

		return writeErr(err)
	}

	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)

	_, _ = fmt.Fprintln(tw, "CHANGE\tWHEN\tRULE\tACTION\tBY\tBEFORE\tAFTER\tNOTE")

	for _, c := range cs {
		by := c.GetActor()
		if c.GetFromPeer() {
			by = "peer " + shortID(c.GetActor())
		}

		var notes []string

		if c.GetUndoes() != 0 {
			notes = append(notes, "undoes "+strconv.FormatInt(c.GetUndoes(), 10))
		}

		if c.GetUndoneBy() != 0 {
			notes = append(notes, "undone by "+strconv.FormatInt(c.GetUndoneBy(), 10))
		}

		_, _ = fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			c.GetId(), c.GetAt().AsTime().Local().Format(time.DateTime),
			shortRuleID(c.GetRuleId()), actionName(c.GetAction()), orDash(by),
			snapshotText(c.GetBefore()), snapshotText(c.GetAfter()),
			orDash(strings.Join(notes, ", ")))
	}

	return writeErr(tw.Flush())
}

func actionName(a localv1.RuleAction) string {
	switch a {
	case localv1.RuleAction_RULE_ACTION_ADD:
		return "add"
	case localv1.RuleAction_RULE_ACTION_EDIT:
		return "edit"
	case localv1.RuleAction_RULE_ACTION_DELETE:
		return "delete"
	case localv1.RuleAction_RULE_ACTION_UNDO:
		return "undo"
	case localv1.RuleAction_RULE_ACTION_UNSPECIFIED:
		fallthrough
	default:
		return "?"
	}
}

func snapshotText(s *localv1.RuleSnapshot) string {
	if s == nil {
		return "-"
	}

	where := tierName(s.GetTier())

	switch s.GetTier() {
	case localv1.RuleTier_RULE_TIER_PARENT:
		where += " " + s.GetFolderId()
	case localv1.RuleTier_RULE_TIER_PROJECT:
		where += " " + s.GetFolderId() + "/" + s.GetProject()
	case localv1.RuleTier_RULE_TIER_UNSPECIFIED, localv1.RuleTier_RULE_TIER_GLOBAL:
	}

	return fmt.Sprintf("%s %q (%s)", kindName(s.GetKind()), s.GetPattern(), where)
}

func rulesUndoCommand() *cli.Command {
	return &cli.Command{
		Name:      "undo",
		Usage:     "undo a change from the history",
		ArgsUsage: "<change>",
		Description: "The rule goes back to what it was before the change, as a new change\n" +
			"that replicates to every peer. A change the rule has moved on from since\n" +
			"cannot be undone; undo the later change first.",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			if cmd.Args().Len() != 1 {
				return errors.New("give a change number from 'ladulas sync rules history'")
			}

			id, err := strconv.ParseInt(cmd.Args().First(), 10, 64)
			if err != nil {
				return fmt.Errorf("change number %q: %w", cmd.Args().First(), err)
			}

			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Rules.UndoRuleChange(ctx, &localv1.UndoRuleChangeRequest{
				Id:    id,
				Actor: cliActor,
			})
			if err != nil {
				return fmt.Errorf("undo: %w", err)
			}

			_, err = fmt.Fprintf(cmd.Root().Writer, "Undid change %d as change %d.\n",
				id, res.GetChange().GetId())

			return writeErr(err)
		},
	}
}

func rulesPendingCommand() *cli.Command {
	return &cli.Command{
		Name:  "pending",
		Usage: "list large files waiting for an approval",
		Flags: scopeFlags(),
		Action: func(ctx context.Context, cmd *cli.Command) error {
			c, err := clients(cmd)
			if err != nil {
				return err
			}

			res, err := c.Rules.ListPendingLargeFiles(ctx, &localv1.ListPendingLargeFilesRequest{
				Folder:  cmd.String("folder"),
				Project: cmd.String(projectFlag),
			})
			if err != nil {
				return fmt.Errorf("list pending large files: %w", err)
			}

			w := cmd.Root().Writer

			if len(res.GetFiles()) == 0 {
				_, err := fmt.Fprintf(w, "No large files are waiting (limit %s).\n",
					formatBytes(res.GetLimitBytes()))

				return writeErr(err)
			}

			tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)

			_, _ = fmt.Fprintf(tw, "Files over %s need an approval: ladulas sync rules approve.\n\n",
				formatBytes(res.GetLimitBytes()))
			_, _ = fmt.Fprintln(tw, "FOLDER\tPROJECT\tPATH\tSIZE")

			for _, f := range res.GetFiles() {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
					f.GetFolderId(), f.GetProject(), f.GetPath(), formatBytes(f.GetSize()))
			}

			return writeErr(tw.Flush())
		},
	}
}

func formatBytes(n int64) string {
	const unit = 1024

	if n < unit {
		return fmt.Sprintf("%d B", n)
	}

	div, exp := int64(unit), 0

	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}

	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
