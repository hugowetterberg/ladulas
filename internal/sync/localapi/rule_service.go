package localapi

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/rulesync"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// RuleService implements localv1connect.RuleServiceHandler on top of the
// rule store. Changes made through it replicate to every peer.
type RuleService struct {
	rules   *rules.Store
	index   *index.Index
	protect func(ctx context.Context, id string) (rules.StoredRule, error)
}

// SetProtector sets how an agent machine has a rule made a person's: by
// asking a trusted machine, where a person approves (decision BM). Without
// one, protecting on an agent machine is refused.
func (s *RuleService) SetProtector(fn func(ctx context.Context, id string) (rules.StoredRule, error)) {
	s.protect = fn
}

var _ localv1connect.RuleServiceHandler = (*RuleService)(nil)

// NewRuleService creates the service.
func NewRuleService(store *rules.Store, ix *index.Index) *RuleService {
	return &RuleService{rules: store, index: ix}
}

// ListRules implements localv1connect.RuleServiceHandler.
func (s *RuleService) ListRules(
	ctx context.Context, req *localv1.ListRulesRequest,
) (*localv1.ListRulesResponse, error) {
	var kind rules.Kind

	if req.GetKind() != localv1.RuleKind_RULE_KIND_UNSPECIFIED {
		k, err := kindFromProto(req.GetKind())
		if err != nil {
			return nil, err
		}

		kind = k
	}

	all, err := s.rules.ListAll(ctx, kind)
	if err != nil {
		return nil, ruleError(err)
	}

	var filter *rules.Scope

	if req.GetAppliesTo() != nil {
		sc, err := s.scope(ctx, req.GetAppliesTo())
		if err != nil {
			return nil, err
		}

		filter = &sc
	}

	var res localv1.ListRulesResponse

	for _, r := range all {
		if filter != nil && !applies(r.Scope, *filter) {
			continue
		}

		res.Rules = append(res.Rules, ruleToProto(r))
	}

	return &res, nil
}

// applies reports whether a rule in scope r applies to what filter names:
// every rule for the global tier, the global and folder rules for a
// parent folder, and all three tiers for a project.
func applies(r, filter rules.Scope) bool {
	switch filter.Tier {
	case rules.TierGlobal:
		return r.Tier == rules.TierGlobal
	case rules.TierParent:
		return r.Tier == rules.TierGlobal ||
			(r.Tier == rules.TierParent && r.FolderID == filter.FolderID)
	case rules.TierProject, rules.TierDefault:
		fallthrough
	default:
		return r.Covers(filter.FolderID, filter.Project)
	}
}

// AddRule implements localv1connect.RuleServiceHandler.
func (s *RuleService) AddRule(
	ctx context.Context, req *localv1.AddRuleRequest,
) (*localv1.AddRuleResponse, error) {
	kind, err := kindFromProto(req.GetKind())
	if err != nil {
		return nil, err
	}

	sc, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}

	r, err := s.rules.AddBy(ctx, actor(req.GetActor()), kind, sc, req.GetPattern())
	if err != nil {
		return nil, ruleError(err)
	}

	return &localv1.AddRuleResponse{Rule: ruleToProto(r)}, nil
}

// UpdateRule implements localv1connect.RuleServiceHandler.
func (s *RuleService) UpdateRule(
	ctx context.Context, req *localv1.UpdateRuleRequest,
) (*localv1.UpdateRuleResponse, error) {
	id, err := s.rules.ResolveID(ctx, req.GetId())
	if err != nil {
		return nil, ruleError(err)
	}

	r, err := s.rules.Update(ctx, actor(req.GetActor()), id, req.GetPattern())
	if err != nil {
		return nil, ruleError(err)
	}

	return &localv1.UpdateRuleResponse{Rule: ruleToProto(r)}, nil
}

// PromoteRule implements localv1connect.RuleServiceHandler.
func (s *RuleService) PromoteRule(
	ctx context.Context, req *localv1.PromoteRuleRequest,
) (*localv1.PromoteRuleResponse, error) {
	var to rules.Tier

	switch req.GetTier() {
	case localv1.RuleTier_RULE_TIER_GLOBAL:
		to = rules.TierGlobal
	case localv1.RuleTier_RULE_TIER_PARENT:
		to = rules.TierParent
	case localv1.RuleTier_RULE_TIER_PROJECT, localv1.RuleTier_RULE_TIER_UNSPECIFIED:
		fallthrough
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("a rule can be promoted to the parent or the global tier"))
	}

	id, err := s.rules.ResolveID(ctx, req.GetId())
	if err != nil {
		return nil, ruleError(err)
	}

	r, err := s.rules.Promote(ctx, actor(req.GetActor()), id, to)
	if err != nil {
		return nil, ruleError(err)
	}

	return &localv1.PromoteRuleResponse{Rule: ruleToProto(r)}, nil
}

// DeleteRule implements localv1connect.RuleServiceHandler.
func (s *RuleService) DeleteRule(
	ctx context.Context, req *localv1.DeleteRuleRequest,
) (*localv1.DeleteRuleResponse, error) {
	id, err := s.rules.ResolveID(ctx, req.GetId())
	if err != nil {
		return nil, ruleError(err)
	}

	err = s.rules.DeleteBy(ctx, actor(req.GetActor()), id)
	if err != nil {
		return nil, ruleError(err)
	}

	return &localv1.DeleteRuleResponse{}, nil
}

// ListRuleHistory implements localv1connect.RuleServiceHandler.
func (s *RuleService) ListRuleHistory(
	ctx context.Context, req *localv1.ListRuleHistoryRequest,
) (*localv1.ListRuleHistoryResponse, error) {
	hs, err := s.rules.History(ctx, rules.HistoryFilter{
		RuleID: req.GetRuleId(),
		Before: req.GetBefore(),
		Limit:  int(req.GetLimit()),
	})
	if err != nil {
		return nil, ruleError(err)
	}

	var res localv1.ListRuleHistoryResponse

	for _, h := range hs {
		res.Changes = append(res.Changes, changeToProto(h))
	}

	return &res, nil
}

// UndoRuleChange implements localv1connect.RuleServiceHandler.
func (s *RuleService) UndoRuleChange(
	ctx context.Context, req *localv1.UndoRuleChangeRequest,
) (*localv1.UndoRuleChangeResponse, error) {
	h, err := s.rules.Undo(ctx, actor(req.GetActor()), req.GetId())
	if err != nil {
		return nil, ruleError(err)
	}

	return &localv1.UndoRuleChangeResponse{Change: changeToProto(h)}, nil
}

// ProtectRule implements localv1connect.RuleServiceHandler.
func (s *RuleService) ProtectRule(
	ctx context.Context, req *localv1.ProtectRuleRequest,
) (*localv1.ProtectRuleResponse, error) {
	id, err := s.rules.ResolveID(ctx, req.GetId())
	if err != nil {
		return nil, ruleError(err)
	}

	// On an agent machine nothing here can make a rule a person's that the
	// trusted machines would believe: a trusted machine asks a person. MCP
	// is the agent everywhere, and is not offered even that.
	who := actor(req.GetActor())

	if !s.rules.MachineTrusted() && who != rules.ActorMCP && s.protect != nil {
		r, err := s.protect(ctx, id)
		if err != nil {
			return nil, ruleError(err)
		}

		return &localv1.ProtectRuleResponse{Rule: ruleToProto(r)}, nil
	}

	r, err := s.rules.Protect(ctx, who, id)
	if err != nil {
		return nil, ruleError(err)
	}

	return &localv1.ProtectRuleResponse{Rule: ruleToProto(r)}, nil
}

// ListPendingLargeFiles implements localv1connect.RuleServiceHandler.
func (s *RuleService) ListPendingLargeFiles(
	ctx context.Context, req *localv1.ListPendingLargeFilesRequest,
) (*localv1.ListPendingLargeFilesResponse, error) {
	folderID := ""

	if req.GetFolder() != "" {
		id, err := s.folderID(ctx, req.GetFolder())
		if err != nil {
			return nil, err
		}

		folderID = id
	}

	files, err := s.rules.PendingLargeFiles(ctx, folderID, req.GetProject())
	if err != nil {
		return nil, ruleError(err)
	}

	res := localv1.ListPendingLargeFilesResponse{LimitBytes: s.rules.LargeFileLimit()}

	for _, f := range files {
		res.Files = append(res.Files, &localv1.PendingLargeFile{
			FolderId: f.FolderID,
			Project:  f.Project,
			Path:     f.Path,
			Size:     f.Size,
		})
	}

	return &res, nil
}

// folderID resolves a parent folder given by its shared ID or its local
// path. A shared ID this machine does not have is accepted as it is: a
// rule may be meant for a folder only peers have.
func (s *RuleService) folderID(ctx context.Context, ref string) (string, error) {
	if !strings.ContainsRune(ref, filepath.Separator) {
		return ref, nil
	}

	abs, err := filepath.Abs(ref)
	if err != nil {
		return "", connect.NewError(connect.CodeInvalidArgument, err)
	}

	folders, err := s.index.Folders(ctx)
	if err != nil {
		return "", connect.NewError(connect.CodeInternal, err)
	}

	for _, f := range folders {
		if filepath.Clean(f.Path) == abs {
			return f.FolderID, nil
		}
	}

	return "", connect.NewError(connect.CodeNotFound,
		fmt.Errorf("no parent folder at %s", abs))
}

func (s *RuleService) scope(ctx context.Context, sc *localv1.RuleScope) (rules.Scope, error) {
	var out rules.Scope

	switch sc.GetTier() {
	case localv1.RuleTier_RULE_TIER_GLOBAL:
		out.Tier = rules.TierGlobal
	case localv1.RuleTier_RULE_TIER_PARENT:
		out.Tier = rules.TierParent
	case localv1.RuleTier_RULE_TIER_PROJECT:
		out.Tier = rules.TierProject
	case localv1.RuleTier_RULE_TIER_UNSPECIFIED:
		fallthrough
	default:
		return rules.Scope{}, connect.NewError(connect.CodeInvalidArgument,
			errors.New("give a rule tier"))
	}

	if sc.GetFolder() != "" {
		id, err := s.folderID(ctx, sc.GetFolder())
		if err != nil {
			return rules.Scope{}, err
		}

		out.FolderID = id
	}

	out.Project = sc.GetProject()

	return out, nil
}

func actor(a string) rules.Actor {
	if a == "" {
		return rules.ActorLocal
	}

	return rules.Actor(a)
}

func kindFromProto(k localv1.RuleKind) (rules.Kind, error) {
	switch k {
	case localv1.RuleKind_RULE_KIND_IGNORE:
		return rules.Ignore, nil
	case localv1.RuleKind_RULE_KIND_DEMOTE:
		return rules.Demote, nil
	case localv1.RuleKind_RULE_KIND_APPROVE:
		return rules.Approve, nil
	case localv1.RuleKind_RULE_KIND_UNSPECIFIED:
		fallthrough
	default:
		return "", connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("unknown rule kind %v", k))
	}
}

func kindToProto(k rules.Kind) localv1.RuleKind {
	switch k {
	case rules.Ignore:
		return localv1.RuleKind_RULE_KIND_IGNORE
	case rules.Demote:
		return localv1.RuleKind_RULE_KIND_DEMOTE
	case rules.Approve:
		return localv1.RuleKind_RULE_KIND_APPROVE
	default:
		return localv1.RuleKind_RULE_KIND_UNSPECIFIED
	}
}

func tierToProto(t rules.Tier) localv1.RuleTier {
	switch t {
	case rules.TierGlobal:
		return localv1.RuleTier_RULE_TIER_GLOBAL
	case rules.TierParent:
		return localv1.RuleTier_RULE_TIER_PARENT
	case rules.TierProject:
		return localv1.RuleTier_RULE_TIER_PROJECT
	case rules.TierDefault:
		fallthrough
	default:
		return localv1.RuleTier_RULE_TIER_UNSPECIFIED
	}
}

func ruleToProto(r rules.StoredRule) *localv1.Rule {
	return &localv1.Rule{
		Id:         r.ID,
		Kind:       kindToProto(r.Kind),
		Tier:       tierToProto(r.Scope.Tier),
		FolderId:   r.Scope.FolderID,
		Project:    r.Scope.Project,
		Position:   r.Position,
		Pattern:    r.Pattern.Source,
		Modified:   timestamppb.New(r.Modified),
		ModifiedBy: r.ModifiedBy,
		Owner:      ownerToProto(r.Owner),
	}
}

func ownerToProto(o rules.Owner) localv1.RuleOwner {
	switch o {
	case rules.OwnerPerson:
		return localv1.RuleOwner_RULE_OWNER_PERSON
	case rules.OwnerAgent:
		return localv1.RuleOwner_RULE_OWNER_AGENT
	default:
		return localv1.RuleOwner_RULE_OWNER_UNSPECIFIED
	}
}

func snapshotToProto(s *rules.Snapshot) *localv1.RuleSnapshot {
	if s == nil {
		return nil
	}

	return &localv1.RuleSnapshot{
		Kind:     kindToProto(s.Kind),
		Tier:     tierToProto(s.Tier),
		FolderId: s.FolderID,
		Project:  s.Project,
		Position: s.Position,
		Pattern:  s.Pattern,
		Owner:    ownerToProto(s.Owner),
	}
}

func changeToProto(h rules.HistoryEntry) *localv1.RuleChange {
	out := localv1.RuleChange{
		Id:         h.ID,
		At:         timestamppb.New(h.At),
		RuleId:     h.RuleID,
		FromPeer:   h.Source == rules.SourcePeer,
		Actor:      h.Actor,
		ModifiedBy: h.ModifiedBy,
		Before:     snapshotToProto(h.Before),
		After:      snapshotToProto(h.After),
		Undoes:     h.Undoes,
		UndoneBy:   h.UndoneBy,
	}

	switch h.Action {
	case rules.ActionAdd:
		out.Action = localv1.RuleAction_RULE_ACTION_ADD
	case rules.ActionEdit:
		out.Action = localv1.RuleAction_RULE_ACTION_EDIT
	case rules.ActionDelete:
		out.Action = localv1.RuleAction_RULE_ACTION_DELETE
	case rules.ActionUndo:
		out.Action = localv1.RuleAction_RULE_ACTION_UNDO
	}

	return &out
}

func ruleError(err error) error {
	code := connect.CodeInternal

	switch {
	case errors.Is(err, rules.ErrNotFound):
		code = connect.CodeNotFound
	case errors.Is(err, rules.ErrBadPattern), errors.Is(err, rules.ErrInvalidRule),
		errors.Is(err, rules.ErrAmbiguousID), errors.Is(err, rules.ErrInvalidPromotion):
		code = connect.CodeInvalidArgument
	case errors.Is(err, rules.ErrUndoStale), errors.Is(err, rules.ErrAlreadyUndone),
		errors.Is(err, rules.ErrUnprotect):
		code = connect.CodeFailedPrecondition
	case errors.Is(err, rules.ErrPersonsRule), errors.Is(err, rules.ErrNotAPerson),
		errors.Is(err, rulesync.ErrProtectDeclined):
		code = connect.CodePermissionDenied
	case errors.Is(err, rulesync.ErrNoTrustedMachine):
		code = connect.CodeUnavailable
	}

	return connect.NewError(code, err)
}
