package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// RuleInfo is a stored rule.
type RuleInfo struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind" jsonschema:"ignore, demote or approve"`
	Tier       string    `json:"tier" jsonschema:"global, parent or project"`
	Folder     string    `json:"folder,omitempty"`
	Project    string    `json:"project,omitempty"`
	Position   int64     `json:"position"`
	Pattern    string    `json:"pattern"`
	Modified   time.Time `json:"modified"`
	ModifiedBy PeerRef   `json:"modified_by"`
	Owner      string    `json:"owner" jsonschema:"person or agent: a person's ignore rule cannot be edited, moved or deleted over MCP, and no rule added here undoes it"` //nolint:lll // a struct tag cannot be split across lines
}

// DefaultRule is a rule of the built-in defaults layer, which sits below
// the stored tiers and cannot be edited, only overridden with a negated
// pattern in a tier above.
type DefaultRule struct {
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
}

// RuleList is what list_rules returns.
type RuleList struct {
	Rules          []RuleInfo    `json:"rules"`
	Defaults       []DefaultRule `json:"defaults,omitempty"`
	LargeFileLimit int64         `json:"large_file_limit_bytes"`
}

// RuleChange is an entry of the rule history.
type RuleChange struct {
	ID       int64           `json:"id"`
	At       time.Time       `json:"at"`
	RuleID   string          `json:"rule_id"`
	Action   string          `json:"action" jsonschema:"add, edit, delete or undo"`
	FromPeer bool            `json:"from_peer"`
	Actor    string          `json:"actor,omitempty" jsonschema:"who made a local change: cli, app or mcp"`
	By       PeerRef         `json:"by"`
	Before   *rules.Snapshot `json:"before,omitempty"`
	After    *rules.Snapshot `json:"after,omitempty"`
	Undoes   int64           `json:"undoes,omitempty"`
	UndoneBy int64           `json:"undone_by,omitempty"`
}

type listRulesIn struct {
	Target

	Kind            string `json:"kind,omitempty" jsonschema:"ignore, demote or approve; empty lists every kind"`
	IncludeDefaults bool   `json:"include_defaults,omitempty" jsonschema:"also list the built-in defaults"`
}

type addRuleIn struct {
	Kind    string `json:"kind" jsonschema:"ignore (not synced), demote (polled instead of watched) or approve (a large file allowed to sync; project tier only)"` //nolint:lll // a struct tag cannot be split across lines
	Tier    string `json:"tier" jsonschema:"global (every parent folder), parent (one parent folder) or project (one project)"`                                    //nolint:lll // a struct tag cannot be split across lines
	Pattern string `json:"pattern" jsonschema:"a gitignore-syntax pattern, relative to the project root; a leading ! re-includes"`                                 //nolint:lll // a struct tag cannot be split across lines

	Target
}

type editRuleIn struct {
	ID      string `json:"id" jsonschema:"the rule's ID, or a unique prefix of it"`
	Pattern string `json:"pattern" jsonschema:"the new gitignore-syntax pattern"`
}

type promoteRuleIn struct {
	ID string `json:"id" jsonschema:"the rule's ID, or a unique prefix of it"`
	To string `json:"to" jsonschema:"parent (the project's parent folder) or global"`
}

type deleteRuleIn struct {
	ID string `json:"id" jsonschema:"the rule's ID, or a unique prefix of it"`
}

type ruleHistoryIn struct {
	RuleID string `json:"rule_id,omitempty" jsonschema:"only the changes of this rule"`
	Limit  int    `json:"limit,omitempty" jsonschema:"at most this many changes, newest first (default 50)"`
}

// RuleHistory is what rule_history returns.
type RuleHistory struct {
	Changes []RuleChange `json:"changes"`
}

// DeleteResult is what delete_rule returns.
type DeleteResult struct {
	ID      string `json:"id"`
	Deleted bool   `json:"deleted"`
}

func (s *Server) addRuleTools() {
	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "list_rules",
		Title: "List rules",
		Description: "List ignore, demotion and large-file approval rules. Rules use gitignore " +
			"syntax and sit in three tiers: global, per parent folder and per project, " +
			"above a built-in defaults layer. With a path or a project, lists the rules " +
			"that apply there. Each rule's owner is person or agent: an ignore rule a " +
			"person set cannot be changed here, and a negation added here does not " +
			"re-include what it ignores; ask the user to change it in the Ladulås app.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.listRules)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "add_rule",
		Title: "Add a rule",
		Description: "Add an ignore, demotion or approval rule. It replicates to every peer, " +
			"and is recorded in the rule history, where the user can undo it. Files a new " +
			"ignore rule matches stay on every machine and stop being tracked. The parent " +
			"tier needs folder (or a path); the project tier needs a project.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)},
	}, s.addRule)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "edit_rule",
		Title:       "Edit a rule",
		Description: "Change a rule's pattern. Recorded in the rule history, where the user can undo it.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true},
	}, s.editRule)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "promote_rule",
		Title: "Promote a rule",
		Description: "Move a rule to a broader tier: a project rule to its parent folder (parent) " +
			"or to global, a parent folder rule to global. It keeps its ID, kind and pattern, " +
			"and goes to the end of the new tier, where it takes precedence over the rules " +
			"already there. Use it when a rule made for one project belongs to every project " +
			"in the folder, or everywhere. Recorded in the rule history, where the user can undo it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)},
	}, s.promoteRule)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:        "delete_rule",
		Title:       "Delete a rule",
		Description: "Delete a rule on every peer. Recorded in the rule history, where the user can undo it.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true},
	}, s.deleteRule)

	mcp.AddTool(s.mcp, &mcp.Tool{
		Name:  "rule_history",
		Title: "Rule history",
		Description: "List the changes to rules and approvals, newest first: who made each one " +
			"(this machine's cli, app or mcp, or a peer) and what it changed.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.ruleHistory)
}

func parseKind(k string) (rules.Kind, error) {
	kind := rules.Kind(strings.ToLower(k))
	if !kind.Valid() {
		return "", fmt.Errorf("kind must be ignore, demote or approve, not %q", k)
	}

	return kind, nil
}

func (s *Server) listRules(
	ctx context.Context, _ *mcp.CallToolRequest, in listRulesIn,
) (*mcp.CallToolResult, RuleList, error) {
	var kind rules.Kind

	if in.Kind != "" {
		k, err := parseKind(in.Kind)
		if err != nil {
			return nil, RuleList{}, err
		}

		kind = k
	}

	filter, err := s.filter(ctx, in.Target)
	if err != nil {
		return nil, RuleList{}, err
	}

	all, err := s.opts.Rules.ListAll(ctx, kind)
	if err != nil {
		return nil, RuleList{}, fmt.Errorf("list rules: %w", err)
	}

	names := s.peerNames(ctx)
	out := RuleList{Rules: []RuleInfo{}, LargeFileLimit: s.opts.Rules.LargeFileLimit()}

	for _, r := range all {
		if !ruleApplies(r.Scope, filter) {
			continue
		}

		out.Rules = append(out.Rules, ruleInfo(r, names))
	}

	if in.IncludeDefaults {
		kinds := []rules.Kind{rules.Ignore, rules.Demote, rules.Approve}
		if kind != "" {
			kinds = []rules.Kind{kind}
		}

		for _, k := range kinds {
			for _, d := range rules.Defaults(k) {
				out.Defaults = append(out.Defaults, DefaultRule{Kind: string(k), Pattern: d.Pattern.Source})
			}
		}
	}

	return nil, out, nil
}

// ruleApplies reports whether a rule in scope sc applies where the filter
// points: every rule with no filter, the global and folder rules for a
// parent folder, and all three tiers for a project.
func ruleApplies(sc rules.Scope, f folderFilter) bool {
	switch {
	case f.any:
		return true
	case f.project == "":
		return sc.Tier == rules.TierGlobal ||
			(sc.Tier == rules.TierParent && sc.FolderID == f.folderID)
	default:
		return sc.Covers(f.folderID, f.project)
	}
}

func (s *Server) addRule(
	ctx context.Context, _ *mcp.CallToolRequest, in addRuleIn,
) (*mcp.CallToolResult, RuleInfo, error) {
	kind, err := parseKind(in.Kind)
	if err != nil {
		return nil, RuleInfo{}, err
	}

	sc, err := s.scope(ctx, in.Tier, in.Target)
	if err != nil {
		return nil, RuleInfo{}, err
	}

	r, err := s.opts.Rules.AddBy(ctx, Actor, kind, sc, in.Pattern)
	if err != nil {
		return nil, RuleInfo{}, fmt.Errorf("add rule: %w", err)
	}

	return nil, ruleInfo(r, s.peerNames(ctx)), nil
}

// scope turns a tier and a Target into a rule scope.
func (s *Server) scope(ctx context.Context, tier string, t Target) (rules.Scope, error) {
	switch rules.Tier(strings.ToLower(tier)) {
	case rules.TierGlobal:
		if !t.empty() {
			return rules.Scope{}, errors.New("a global rule takes no path, folder or project")
		}

		return rules.Global(), nil
	case rules.TierParent:
		if t.Path == "" && t.Project == "" {
			if t.Folder == "" {
				return rules.Scope{}, errors.New("a parent-folder rule needs folder or path")
			}

			f, err := s.folderByID(ctx, t.Folder)
			if err != nil {
				return rules.Scope{}, err
			}

			return rules.ParentFolder(f.FolderID), nil
		}

		loc, err := s.resolve(ctx, t)
		if err != nil {
			return rules.Scope{}, err
		}

		return rules.ParentFolder(loc.Folder.FolderID), nil
	case rules.TierProject:
		loc, err := s.resolve(ctx, t)
		if err != nil {
			return rules.Scope{}, err
		}

		return rules.ProjectScope(loc.Folder.FolderID, loc.Project), nil
	case rules.TierDefault:
		// The built-in defaults are not edited through rules.
		fallthrough
	default:
		return rules.Scope{}, fmt.Errorf("tier must be global, parent or project, not %q", tier)
	}
}

func (s *Server) editRule(
	ctx context.Context, _ *mcp.CallToolRequest, in editRuleIn,
) (*mcp.CallToolResult, RuleInfo, error) {
	id, err := s.opts.Rules.ResolveID(ctx, in.ID)
	if err != nil {
		return nil, RuleInfo{}, fmt.Errorf("rule %q: %w", in.ID, err)
	}

	r, err := s.opts.Rules.Update(ctx, Actor, id, in.Pattern)
	if err != nil {
		return nil, RuleInfo{}, fmt.Errorf("edit rule: %w", err)
	}

	return nil, ruleInfo(r, s.peerNames(ctx)), nil
}

func (s *Server) promoteRule(
	ctx context.Context, _ *mcp.CallToolRequest, in promoteRuleIn,
) (*mcp.CallToolResult, RuleInfo, error) {
	var to rules.Tier

	switch strings.ToLower(in.To) {
	case "parent", "folder":
		to = rules.TierParent
	case "global":
		to = rules.TierGlobal
	default:
		return nil, RuleInfo{}, fmt.Errorf("to must be parent or global, not %q", in.To)
	}

	id, err := s.opts.Rules.ResolveID(ctx, in.ID)
	if err != nil {
		return nil, RuleInfo{}, fmt.Errorf("rule %q: %w", in.ID, err)
	}

	r, err := s.opts.Rules.Promote(ctx, Actor, id, to)
	if err != nil {
		return nil, RuleInfo{}, fmt.Errorf("promote rule: %w", err)
	}

	return nil, ruleInfo(r, s.peerNames(ctx)), nil
}

func (s *Server) deleteRule(
	ctx context.Context, _ *mcp.CallToolRequest, in deleteRuleIn,
) (*mcp.CallToolResult, DeleteResult, error) {
	id, err := s.opts.Rules.ResolveID(ctx, in.ID)
	if err != nil {
		return nil, DeleteResult{}, fmt.Errorf("rule %q: %w", in.ID, err)
	}

	err = s.opts.Rules.DeleteBy(ctx, Actor, id)
	if err != nil {
		return nil, DeleteResult{}, fmt.Errorf("delete rule: %w", err)
	}

	return nil, DeleteResult{ID: id, Deleted: true}, nil
}

func (s *Server) ruleHistory(
	ctx context.Context, _ *mcp.CallToolRequest, in ruleHistoryIn,
) (*mcp.CallToolResult, RuleHistory, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}

	ruleID := in.RuleID
	if ruleID != "" {
		id, err := s.opts.Rules.ResolveID(ctx, ruleID)
		if err == nil {
			ruleID = id
		}
	}

	hs, err := s.opts.Rules.History(ctx, rules.HistoryFilter{RuleID: ruleID, Limit: limit})
	if err != nil {
		return nil, RuleHistory{}, fmt.Errorf("rule history: %w", err)
	}

	names := s.peerNames(ctx)
	out := RuleHistory{Changes: []RuleChange{}}

	for _, h := range hs {
		out.Changes = append(out.Changes, RuleChange{
			ID:       h.ID,
			At:       h.At,
			RuleID:   h.RuleID,
			Action:   string(h.Action),
			FromPeer: h.Source == rules.SourcePeer,
			Actor:    h.Actor,
			By:       PeerRef{ID: h.ModifiedBy, Name: names[h.ModifiedBy]},
			Before:   h.Before,
			After:    h.After,
			Undoes:   h.Undoes,
			UndoneBy: h.UndoneBy,
		})
	}

	return nil, out, nil
}

func ruleInfo(r rules.StoredRule, names map[string]string) RuleInfo {
	return RuleInfo{
		ID:         r.ID,
		Kind:       string(r.Kind),
		Tier:       string(r.Scope.Tier),
		Folder:     r.Scope.FolderID,
		Project:    r.Scope.Project,
		Position:   r.Position,
		Pattern:    r.Pattern.Source,
		Modified:   r.Modified,
		ModifiedBy: PeerRef{ID: r.ModifiedBy, Name: names[r.ModifiedBy]},
		Owner:      string(r.Owner),
	}
}
