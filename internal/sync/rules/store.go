package rules

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
)

// ErrNotFound is returned for a rule ID that does not exist, or that has
// been deleted.
var ErrNotFound = errors.New("rule not found")

// ErrAmbiguousID is returned for a rule ID prefix that several rules
// share.
var ErrAmbiguousID = errors.New("ambiguous rule ID")

// ErrInvalidRule is returned for a rule whose kind and scope do not fit
// together.
var ErrInvalidRule = errors.New("invalid rule")

// ErrInvalidPromotion is returned for a promotion to a tier that is not
// broader than the rule's own.
var ErrInvalidPromotion = errors.New("invalid rule promotion")

// ErrPersonsRule is returned when an agent tries to edit, move, delete or
// undo a person's ignore rule (decision BM).
var ErrPersonsRule = errors.New(
	"this ignore rule is a person's, and an agent cannot edit, move or delete it; " +
		"a person can change it in the Ladulås app")

// ErrNotAPerson is returned when an agent tries to make a rule a person's.
var ErrNotAPerson = errors.New(
	"only a person can make a rule a person's: protect it in the Ladulås app, " +
		"or with the CLI on a trusted machine")

// ErrProtectChanged is returned when a rule a person approved protecting
// has changed since they were asked.
var ErrProtectChanged = errors.New(
	"the rule changed while a person was being asked to protect it; ask again")

// DefaultLargeFileLimit is the size above which a file is synced only when
// an approval in its project matches it.
const DefaultLargeFileLimit int64 = 100 << 20

// Scope says which tier, and which parent folder and project within it, a
// stored rule belongs to.
type Scope struct {
	Tier Tier
	// FolderID is the shared parent folder ID; set for the parent and
	// project tiers.
	FolderID string
	// Project is the project name; set for the project tier.
	Project string
}

// Global is the scope of global rules.
func Global() Scope { return Scope{Tier: TierGlobal} }

// ParentFolder is the scope of rules for one parent folder.
func ParentFolder(folderID string) Scope {
	return Scope{Tier: TierParent, FolderID: folderID}
}

// ProjectScope is the scope of rules for one project.
func ProjectScope(folderID, project string) Scope {
	return Scope{Tier: TierProject, FolderID: folderID, Project: project}
}

// Covers reports whether a rule in scope s applies to the project.
func (s Scope) Covers(folderID, project string) bool {
	switch s.Tier {
	case TierGlobal:
		return true
	case TierParent:
		return s.FolderID == folderID
	case TierProject:
		return s.FolderID == folderID && s.Project == project
	case TierDefault:
		// The defaults are not stored in a scope.
	}

	return false
}

func (s Scope) validate() error {
	switch s.Tier {
	case TierGlobal:
		if s.FolderID != "" || s.Project != "" {
			return errors.New("a global rule has no folder or project")
		}
	case TierParent:
		if s.FolderID == "" || s.Project != "" {
			return errors.New("a parent folder rule needs a folder and no project")
		}
	case TierProject:
		if s.FolderID == "" || s.Project == "" {
			return errors.New("a project rule needs a folder and a project")
		}
	case TierDefault:
		return errors.New("the built-in defaults are not stored")
	default:
		return fmt.Errorf("unknown rule tier %q", s.Tier)
	}

	return nil
}

func validateKindScope(kind Kind, scope Scope) error {
	if !kind.Valid() {
		return fmt.Errorf("%w: unknown rule kind %q", ErrInvalidRule, kind)
	}

	err := scope.validate()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRule, err)
	}

	if kind == Approve && scope.Tier != TierProject {
		return fmt.Errorf("%w: a large-file approval belongs to a project", ErrInvalidRule)
	}

	return nil
}

// StoredRule is a rule as kept in the database.
type StoredRule struct {
	Rule

	Scope    Scope
	Position int64
	Created  time.Time

	// Version is the rule's version vector.
	Version Version
	// Modified is when the current version was made, and ModifiedBy the
	// peer that made it.
	Modified   time.Time
	ModifiedBy string
}

// Actor says who made a local change: the local API caller, such as
// "cli", "app" or "mcp". It is recorded in the history.
type Actor string

// The actors the store knows. Any other is an agent.
const (
	// ActorLocal is the actor of changes that name none. It counts as the
	// CLI does.
	ActorLocal Actor = "local"
	// ActorCLI is the command line: a person on a trusted machine, the
	// agent on an agent machine.
	ActorCLI Actor = "cli"
	// ActorApp is the desktop application: a person.
	ActorApp Actor = "app"
	// ActorMCP is sync's MCP server: always the agent.
	ActorMCP Actor = "mcp"
	// ActorApproval is a change a person approved on a card, such as an
	// agent machine's request to protect a rule: a person.
	ActorApproval Actor = "approval"
)

// OwnerOf is who a local change by actor belongs to, on a trusted machine
// or an agent machine (decision BM). The desktop application and an
// approved card are a person; MCP is the agent; the CLI is a person on a
// trusted machine and the agent on an agent machine. An actor this does
// not know is the agent.
func OwnerOf(actor Actor, trustedMachine bool) Owner {
	switch actor {
	case ActorApp, ActorApproval:
		return OwnerPerson
	case ActorCLI, ActorLocal:
		if trustedMachine {
			return OwnerPerson
		}
	case ActorMCP:
	}

	return OwnerAgent
}

// ChangeEvent is what a committed change touched: the scopes whose rules
// of each kind changed. A listener reloads the rules of the projects the
// scopes cover.
type ChangeEvent struct {
	Changes []ScopeChange
}

// ScopeChange is one kind of rule changing in one scope.
type ScopeChange struct {
	Kind  Kind
	Scope Scope
}

// Option configures a Store.
type Option func(*Store)

// WithSelf sets this machine's peer ID, which versions of local changes
// are made under.
func WithSelf(id string) Option {
	return func(s *Store) { s.self = id }
}

// WithLargeFileLimit sets the size above which a file needs an approval
// to be synced. Defaults to DefaultLargeFileLimit; zero or less keeps the
// default.
func WithLargeFileLimit(n int64) Option {
	return func(s *Store) {
		if n > 0 {
			s.limit = n
		}
	}
}

// WithMachineTrusted says whether this machine is a trusted machine, which
// decides whether the CLI is a person (see OwnerOf). It is asked at every
// change, since the answer follows the pairings. Without it the machine is
// taken for an agent machine.
func WithMachineTrusted(fn func() bool) Option {
	return func(s *Store) { s.trusted = fn }
}

// WithClock sets the clock that stamps local changes. For tests.
func WithClock(now func() time.Time) Option {
	return func(s *Store) { s.now = now }
}

// WithLogger sets the logger, which reports rows from peers that are
// skipped.
func WithLogger(l *slog.Logger) Option {
	return func(s *Store) {
		if l != nil {
			s.log = l
		}
	}
}

// Store keeps the three database tiers of rules and the large-file
// approvals, as replicated rows with version vectors and tombstones, and
// the history of their changes.
type Store struct {
	db      *sql.DB
	self    string
	limit   int64
	now     func() time.Time
	log     *slog.Logger
	trusted func() bool

	mu        sync.Mutex
	changed   chan struct{}
	listeners []func(ChangeEvent)
}

// NewStore returns a rule store on the state database.
func NewStore(db *sql.DB, opts ...Option) *Store {
	s := Store{
		db:      db,
		limit:   DefaultLargeFileLimit,
		now:     time.Now,
		log:     slog.New(slog.DiscardHandler),
		changed: make(chan struct{}),
	}

	for _, o := range opts {
		o(&s)
	}

	return &s
}

// Self is the peer ID local changes are made under.
func (s *Store) Self() string { return s.self }

// MachineTrusted reports whether this machine is a trusted machine, as far
// as the store has been told.
func (s *Store) MachineTrusted() bool {
	return s.trusted != nil && s.trusted()
}

// OwnerOf is who a local change by actor belongs to on this machine.
func (s *Store) OwnerOf(actor Actor) Owner {
	return OwnerOf(actor, s.MachineTrusted())
}

// guard refuses an agent's change to a person's ignore rule.
func guard(old Row, owner Owner) error {
	if owner != OwnerPerson && old.guards() {
		return fmt.Errorf("%w (rule %s, %q)", ErrPersonsRule, shortID(old.ID), old.Pattern)
	}

	return nil
}

func shortID(id string) string {
	return id[:min(8, len(id))]
}

// LargeFileLimit is the size above which a file needs an approval.
func (s *Store) LargeFileLimit() int64 { return s.limit }

// OnChange registers fn to be called after every committed change, local
// or from a peer, to what a rule says. fn must not block for long.
func (s *Store) OnChange(fn func(ChangeEvent)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.listeners = append(s.listeners, fn)
}

// Changed returns a channel that is closed at the next committed change
// to any rule row, including a change of version only. Replication waits
// on it.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.changed
}

func (s *Store) notify(ev ChangeEvent, rowsChanged bool) {
	s.mu.Lock()

	if rowsChanged {
		close(s.changed)
		s.changed = make(chan struct{})
	}

	listeners := slices.Clone(s.listeners)

	s.mu.Unlock()

	if len(ev.Changes) == 0 {
		return
	}

	for _, fn := range listeners {
		fn(ev)
	}
}

// Add appends a rule to the end of its scope, where it takes precedence
// over the rules already there.
func (s *Store) Add(
	ctx context.Context, kind Kind, scope Scope, pattern string,
) (StoredRule, error) {
	return s.AddBy(ctx, ActorLocal, kind, scope, pattern)
}

// AddBy is Add, recording who made the change.
func (s *Store) AddBy(
	ctx context.Context, actor Actor, kind Kind, scope Scope, pattern string,
) (StoredRule, error) {
	err := validateKindScope(kind, scope)
	if err != nil {
		return StoredRule{}, err
	}

	_, err = ParsePattern(pattern)
	if err != nil {
		return StoredRule{}, err
	}

	id, err := newID()
	if err != nil {
		return StoredRule{}, err
	}

	var out Row

	err = s.write(ctx, func(w *writer) error {
		pos, err := nextPosition(ctx, w.tx, kind, scope)
		if err != nil {
			return err
		}

		out = Row{
			ID:       id,
			Kind:     kind,
			Scope:    scope,
			Position: pos,
			Pattern:  pattern,
			Created:  s.now().UTC(),
			Owner:    s.OwnerOf(actor),
		}

		return w.localChange(nil, &out, actor, 0)
	})
	if err != nil {
		return StoredRule{}, err
	}

	return out.stored()
}

// Update changes a rule's pattern.
func (s *Store) Update(
	ctx context.Context, actor Actor, id, pattern string,
) (StoredRule, error) {
	_, err := ParsePattern(pattern)
	if err != nil {
		return StoredRule{}, err
	}

	var out Row

	err = s.write(ctx, func(w *writer) error {
		old, ok, err := getRow(ctx, w.tx, id)
		if err != nil {
			return err
		}

		if !ok || old.Deleted {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}

		owner := s.OwnerOf(actor)

		err = guard(old, owner)
		if err != nil {
			return err
		}

		out = old
		out.Pattern = pattern
		out.Owner = owner

		return w.localChange(&old, &out, actor, 0)
	})
	if err != nil {
		return StoredRule{}, err
	}

	return out.stored()
}

// Promote moves a rule to a broader tier: a project rule to its parent
// folder or to global, a parent folder rule to global. The rule keeps its
// ID, kind and pattern, and goes to the end of the target scope, where it
// takes precedence over the rules already there. A project rule promoted
// to the folder tier keeps the project's parent folder. Any other move,
// including one to the tier the rule already has, is refused with
// ErrInvalidPromotion.
func (s *Store) Promote(
	ctx context.Context, actor Actor, id string, to Tier,
) (StoredRule, error) {
	var out Row

	err := s.write(ctx, func(w *writer) error {
		old, ok, err := getRow(ctx, w.tx, id)
		if err != nil {
			return err
		}

		if !ok || old.Deleted {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}

		owner := s.OwnerOf(actor)

		err = guard(old, owner)
		if err != nil {
			return err
		}

		scope, err := promotedScope(old.Scope, to)
		if err != nil {
			return err
		}

		err = validateKindScope(old.Kind, scope)
		if err != nil {
			return err
		}

		pos, err := nextPosition(ctx, w.tx, old.Kind, scope)
		if err != nil {
			return err
		}

		out = old
		out.Scope = scope
		out.Position = pos
		out.Owner = owner

		return w.localChange(&old, &out, actor, 0)
	})
	if err != nil {
		return StoredRule{}, err
	}

	return out.stored()
}

// promotedScope is the scope a rule in from moves to when promoted to the
// tier to.
func promotedScope(from Scope, to Tier) (Scope, error) {
	if !to.Valid() {
		return Scope{}, fmt.Errorf("%w: unknown tier %q", ErrInvalidPromotion, to)
	}

	if tierRank(to) >= tierRank(from.Tier) {
		return Scope{}, fmt.Errorf("%w: a %s rule cannot move to the %s tier",
			ErrInvalidPromotion, from.Tier, to)
	}

	switch to {
	case TierGlobal:
		return Global(), nil
	case TierParent:
		return ParentFolder(from.FolderID), nil
	case TierProject, TierDefault:
	}

	return Scope{}, fmt.Errorf("%w: a rule cannot move to the %s tier", ErrInvalidPromotion, to)
}

// tierRank orders the stored tiers from the broadest to the narrowest.
func tierRank(t Tier) int {
	switch t {
	case TierGlobal:
		return 0
	case TierParent:
		return 1
	case TierProject:
		return 2
	case TierDefault:
	}

	return -1
}

// nextPosition is the position after the last rule of a kind in a scope,
// tombstones included.
func nextPosition(ctx context.Context, tx *sql.Tx, kind Kind, scope Scope) (int64, error) {
	var pos int64

	err := tx.QueryRowContext(ctx, `
SELECT coalesce(max(position), 0) + 1 FROM rule
WHERE kind = ? AND tier = ? AND folder_id IS ? AND project IS ?`,
		kind, scope.Tier, nullable(scope.FolderID), nullable(scope.Project),
	).Scan(&pos)
	if err != nil {
		return 0, fmt.Errorf("find rule position: %w", err)
	}

	return pos, nil
}

// Delete removes a rule, leaving a tombstone that replicates the deletion.
func (s *Store) Delete(ctx context.Context, id string) error {
	return s.DeleteBy(ctx, ActorLocal, id)
}

// DeleteBy is Delete, recording who made the change.
func (s *Store) DeleteBy(ctx context.Context, actor Actor, id string) error {
	return s.write(ctx, func(w *writer) error {
		old, ok, err := getRow(ctx, w.tx, id)
		if err != nil {
			return err
		}

		if !ok || old.Deleted {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}

		owner := s.OwnerOf(actor)

		err = guard(old, owner)
		if err != nil {
			return err
		}

		next := old
		next.Deleted = true
		next.Owner = owner

		return w.localChange(&old, &next, actor, 0)
	})
}

// Protect makes a rule a person's (decision BM): for an ignore rule, no
// agent can then edit, move or delete it, and no agent's rule undoes it. It
// is a person's act, so an actor that is not a person is refused with
// ErrNotAPerson; on an agent machine that includes the CLI, which asks a
// trusted machine instead. A rule that is a person's already is returned as
// it is.
func (s *Store) Protect(ctx context.Context, actor Actor, id string) (StoredRule, error) {
	return s.protect(ctx, actor, id, nil)
}

// ProtectAsShown is Protect for a rule a person was shown and approved:
// unless the rule still says what shown says, it is refused with
// ErrProtectChanged. A person who approved protecting one rule has not
// approved protecting whatever an agent machine turned it into while they
// were reading the card.
func (s *Store) ProtectAsShown(ctx context.Context, actor Actor, id string, shown Row) (StoredRule, error) {
	return s.protect(ctx, actor, id, &shown)
}

func (s *Store) protect(ctx context.Context, actor Actor, id string, shown *Row) (StoredRule, error) {
	if s.OwnerOf(actor) != OwnerPerson {
		return StoredRule{}, ErrNotAPerson
	}

	var out Row

	err := s.write(ctx, func(w *writer) error {
		old, ok, err := getRow(ctx, w.tx, id)
		if err != nil {
			return err
		}

		if !ok || old.Deleted {
			return fmt.Errorf("%w: %s", ErrNotFound, id)
		}

		if shown != nil && !old.sameRule(*shown) {
			return fmt.Errorf("%w (rule %s)", ErrProtectChanged, shortID(id))
		}

		out = old

		if old.Owner == OwnerPerson {
			return nil
		}

		out.Owner = OwnerPerson

		return w.localChange(&old, &out, actor, 0)
	})
	if err != nil {
		return StoredRule{}, err
	}

	return out.stored()
}

// Row returns a rule's row as it would be replicated, tombstone or not.
func (s *Store) Row(ctx context.Context, id string) (Row, bool, error) {
	return getRow(ctx, s.db, id)
}

// Get returns a rule that is not deleted.
func (s *Store) Get(ctx context.Context, id string) (StoredRule, error) {
	r, ok, err := getRow(ctx, s.db, id)
	if err != nil {
		return StoredRule{}, err
	}

	if !ok || r.Deleted {
		return StoredRule{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}

	return r.stored()
}

// List returns the rules of one kind in one scope, in evaluation order.
func (s *Store) List(ctx context.Context, kind Kind, scope Scope) ([]StoredRule, error) {
	return listRules(ctx, s.db, `
WHERE deleted = 0 AND kind = ? AND tier = ? AND folder_id IS ? AND project IS ?`,
		kind, scope.Tier, nullable(scope.FolderID), nullable(scope.Project))
}

// ListAll returns every rule of a kind, or of every kind when kind is
// empty, ordered by kind, tier, scope and position.
func (s *Store) ListAll(ctx context.Context, kind Kind) ([]StoredRule, error) {
	if kind == "" {
		return listRules(ctx, s.db, `WHERE deleted = 0`)
	}

	return listRules(ctx, s.db, `WHERE deleted = 0 AND kind = ?`, kind)
}

func listRules(ctx context.Context, q querier, where string, args ...any) ([]StoredRule, error) {
	rows, err := queryRows(ctx, q, where+`
ORDER BY kind, CASE tier WHEN 'global' THEN 0 WHEN 'parent' THEN 1 ELSE 2 END,
         folder_id, project, position, id`, args...)
	if err != nil {
		return nil, err
	}

	out := make([]StoredRule, 0, len(rows))

	for _, r := range rows {
		sr, err := r.stored()
		if err != nil {
			// A stored rule this binary cannot parse, written by a
			// newer peer perhaps, is skipped rather than failing
			// every scan.
			continue
		}

		out = append(out, sr)
	}

	return out, nil
}

// Matcher loads every layer of one kind that applies to a project: the
// defaults, then the global, parent folder and project tiers.
func (s *Store) Matcher(
	ctx context.Context, kind Kind, folderID, project string,
) (*Matcher, error) {
	return matcher(ctx, s.db, kind, folderID, project)
}

func matcher(ctx context.Context, q querier, kind Kind, folderID, project string) (*Matcher, error) {
	all := Defaults(kind)

	stored, err := listRules(ctx, q, `
WHERE deleted = 0 AND kind = ?
AND (tier = 'global'
     OR (tier = 'parent' AND folder_id = ?)
     OR (tier = 'project' AND folder_id = ? AND project = ?))`,
		kind, folderID, folderID, project)
	if err != nil {
		return nil, err
	}

	// listRules orders by tier, then position: the evaluation order.
	for _, r := range stored {
		all = append(all, r.Rule)
	}

	return NewMatcher(all), nil
}

// Engine loads the ignore and demotion matchers for a project.
func (s *Store) Engine(ctx context.Context, folderID, project string) (*Engine, error) {
	ign, err := s.Matcher(ctx, Ignore, folderID, project)
	if err != nil {
		return nil, err
	}

	dem, err := s.Matcher(ctx, Demote, folderID, project)
	if err != nil {
		return nil, err
	}

	return &Engine{Ignore: ign, Demote: dem}, nil
}

// --- Rows ------------------------------------------------------------

// Row is a rule as replicated: its content, whether it is a tombstone, and
// its version.
type Row struct {
	ID       string
	Kind     Kind
	Scope    Scope
	Position int64
	Pattern  string
	Created  time.Time
	Deleted  bool

	Version    Version
	ModifiedNS int64
	ModifiedBy string
	// Owner is who made the current version: a person or an agent.
	Owner Owner
	// Seq is the row's sequence number on the machine that holds it.
	Seq int64
}

// guards reports whether the row is a live ignore rule of a person's,
// which no agent may change.
func (r Row) guards() bool {
	return !r.Deleted && r.Kind == Ignore && r.Owner == OwnerPerson
}

func (r Row) stored() (StoredRule, error) {
	p, err := ParsePattern(r.Pattern)
	if err != nil {
		return StoredRule{}, err
	}

	return StoredRule{
		Rule:       Rule{ID: r.ID, Kind: r.Kind, Tier: r.Scope.Tier, Pattern: p, Owner: r.Owner},
		Scope:      r.Scope,
		Position:   r.Position,
		Created:    r.Created,
		Version:    r.Version,
		Modified:   time.Unix(0, r.ModifiedNS).UTC(),
		ModifiedBy: r.ModifiedBy,
	}, nil
}

// sameContent reports whether two rows say the same thing, versions
// aside. The owner is part of what a rule says: it changes what the rule
// overrules.
func (r Row) sameContent(o Row) bool {
	return r.sameRule(o) && (r.Deleted || r.Owner == o.Owner)
}

// sameRule is sameContent with the owner aside.
func (r Row) sameRule(o Row) bool {
	if r.Deleted || o.Deleted {
		return r.Deleted == o.Deleted
	}

	return r.Kind == o.Kind && r.Scope == o.Scope &&
		r.Position == o.Position && r.Pattern == o.Pattern
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const rowColumns = `id, kind, tier, folder_id, project, position, pattern,
created_at, deleted, version, modified_ns, modified_by, owner, seq`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRow(rs rowScanner) (Row, error) {
	var (
		r                Row
		folder, project  sql.NullString
		created, version string
		deleted          int64
	)

	err := rs.Scan(&r.ID, &r.Kind, &r.Scope.Tier, &folder, &project, &r.Position,
		&r.Pattern, &created, &deleted, &version, &r.ModifiedNS, &r.ModifiedBy, &r.Owner, &r.Seq)
	if err != nil {
		return Row{}, fmt.Errorf("read rule: %w", err)
	}

	r.Scope.FolderID = folder.String
	r.Scope.Project = project.String
	r.Deleted = deleted != 0
	r.Created, _ = time.Parse(time.RFC3339Nano, created)

	r.Version, err = DecodeVersion(version)
	if err != nil {
		return Row{}, err
	}

	return r, nil
}

func queryRows(ctx context.Context, q querier, rest string, args ...any) ([]Row, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+rowColumns+` FROM rule `+rest, args...)
	if err != nil {
		return nil, fmt.Errorf("query rules: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Row

	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("query rules: %w", err)
	}

	return out, nil
}

func getRow(ctx context.Context, q querier, id string) (Row, bool, error) {
	r, err := scanRow(q.QueryRowContext(ctx,
		`SELECT `+rowColumns+` FROM rule WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Row{}, false, nil
	}

	if err != nil {
		return Row{}, false, err
	}

	return r, true, nil
}

func putRow(ctx context.Context, tx *sql.Tx, r Row) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO rule(id, kind, tier, folder_id, project, position, pattern,
                 created_at, deleted, version, modified_ns, modified_by, owner, seq)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
       kind = excluded.kind, tier = excluded.tier,
       folder_id = excluded.folder_id, project = excluded.project,
       position = excluded.position, pattern = excluded.pattern,
       deleted = excluded.deleted, version = excluded.version,
       modified_ns = excluded.modified_ns, modified_by = excluded.modified_by,
       owner = excluded.owner, seq = excluded.seq`,
		r.ID, r.Kind, r.Scope.Tier, nullable(r.Scope.FolderID), nullable(r.Scope.Project),
		r.Position, r.Pattern, r.Created.UTC().Format(time.RFC3339Nano),
		boolInt(r.Deleted), r.Version.Encode(), r.ModifiedNS, r.ModifiedBy, ownerOrAgent(r.Owner), r.Seq)
	if err != nil {
		return fmt.Errorf("write rule %s: %w", r.ID, err)
	}

	return nil
}

// --- Writing ---------------------------------------------------------

// writer is one transaction of changes to rules. It collects what the
// transaction touched, for the listeners and for releasing large files.
type writer struct {
	s   *Store
	ctx context.Context
	tx  *sql.Tx

	rowsChanged bool
	changes     []ScopeChange
	// approvals holds, for every project whose approvals change in this
	// transaction, the approvals as they were before it.
	approvals map[Scope]*Matcher
}

// write runs fn in a transaction whose commit has reached the disk when
// write returns, then tells the listeners. Rule changes are rare, and a
// merged batch that a power loss undid after the peer was told it had been
// merged could bring a deleted rule back.
func (s *Store) write(ctx context.Context, fn func(w *writer) error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("take connection: %w", err)
	}

	defer func() { _ = conn.Close() }()

	_, err = conn.ExecContext(ctx, `PRAGMA synchronous = FULL`)
	if err != nil {
		return fmt.Errorf("set synchronous commit: %w", err)
	}

	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `PRAGMA synchronous = NORMAL`)
	}()

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	w := writer{
		s: s, ctx: ctx, tx: tx,
		approvals: make(map[Scope]*Matcher),
	}

	err = fn(&w)
	if err != nil {
		return err
	}

	err = w.releaseApproved()
	if err != nil {
		return err
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	s.notify(ChangeEvent{Changes: w.changes}, w.rowsChanged)

	return nil
}

// put writes next, with a fresh sequence number unless next.Seq is set
// already. old is the row as it was, nil when there was none; a change of
// content is noted for the listeners.
func (w *writer) put(old *Row, next *Row) error {
	ctx := w.ctx

	for _, r := range []*Row{old, next} {
		if r != nil && r.Kind == Approve {
			err := w.noteApprovals(r.Scope)
			if err != nil {
				return err
			}
		}
	}

	if next.Seq == 0 || (old != nil && next.Seq == old.Seq) {
		seq, err := index.NextSeq(ctx, w.tx)
		if err != nil {
			return err //nolint:wrapcheck // already descriptive
		}

		next.Seq = seq
	}

	err := putRow(ctx, w.tx, *next)
	if err != nil {
		return err
	}

	w.rowsChanged = true

	changed := !next.Deleted
	if old != nil {
		changed = !old.sameContent(*next)
	}

	if changed {
		if old != nil && old.Scope != next.Scope {
			w.noteScope(old.Kind, old.Scope)
		}

		w.noteScope(next.Kind, next.Scope)
	}

	return nil
}

func (w *writer) noteScope(kind Kind, scope Scope) {
	sc := ScopeChange{Kind: kind, Scope: scope}

	for _, c := range w.changes {
		if c == sc {
			return
		}
	}

	w.changes = append(w.changes, sc)
}

// localChange makes next the new version of a rule on this machine: the
// old version with this machine's counter set to the change's sequence
// number. undoes is the history entry an undo undoes, or 0.
func (w *writer) localChange(old, next *Row, actor Actor, undoes int64) error {
	var prev Version
	if old != nil {
		prev = old.Version
	}

	seq, err := index.NextSeq(w.ctx, w.tx)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	next.Seq = seq
	next.Version = prev.With(w.s.self, uint64(seq)) //nolint:gosec // Sequence numbers start at 1.
	next.ModifiedNS = w.s.now().UnixNano()
	next.ModifiedBy = w.s.self

	err = w.put(old, next)
	if err != nil {
		return err
	}

	action := actionFor(old, next)
	if undoes != 0 {
		action = ActionUndo
	}

	err = w.record(HistoryEntry{
		RuleID:     next.ID,
		Action:     action,
		Source:     SourceLocal,
		Actor:      string(actor),
		ModifiedBy: next.ModifiedBy,
		Before:     snapshotOf(old),
		After:      snapshotOf(next),
		Undoes:     undoes,
	})

	return err
}

// Stamp gives rows written before rules were replicated a version and a
// sequence number, so that they reach the peers. The daemon calls it at
// startup, once this machine's ID is known.
func (s *Store) Stamp(ctx context.Context) (int, error) {
	var n int

	err := s.write(ctx, func(w *writer) error {
		rows, err := queryRows(ctx, w.tx, `WHERE seq = 0`)
		if err != nil {
			return err
		}

		for _, r := range rows {
			seq, err := index.NextSeq(ctx, w.tx)
			if err != nil {
				return err //nolint:wrapcheck // already descriptive
			}

			next := r
			next.Seq = seq
			next.Version = r.Version.With(s.self, uint64(seq)) //nolint:gosec // Sequence numbers start at 1.
			next.ModifiedBy = s.self

			if next.ModifiedNS == 0 {
				next.ModifiedNS = r.Created.UnixNano()
			}

			err = w.put(&r, &next)
			if err != nil {
				return err
			}

			n++
		}

		return nil
	})

	return n, err
}

// ResolveID finds the rule whose ID starts with prefix, deleted rules
// excluded. A prefix that matches several rules is an error.
func (s *Store) ResolveID(ctx context.Context, prefix string) (string, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if prefix == "" {
		return "", fmt.Errorf("%w: empty ID", ErrNotFound)
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT id FROM rule WHERE deleted = 0 AND substr(id, 1, ?) = ? LIMIT 2`,
		len(prefix), prefix)
	if err != nil {
		return "", fmt.Errorf("find rule: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var ids []string

	for rows.Next() {
		var id string

		err := rows.Scan(&id)
		if err != nil {
			return "", fmt.Errorf("find rule: %w", err)
		}

		ids = append(ids, id)
	}

	err = rows.Err()
	if err != nil {
		return "", fmt.Errorf("find rule: %w", err)
	}

	switch len(ids) {
	case 0:
		return "", fmt.Errorf("%w: %s", ErrNotFound, prefix)
	case 1:
		return ids[0], nil
	default:
		return "", fmt.Errorf("%w: %s", ErrAmbiguousID, prefix)
	}
}

// ownerOrAgent is the owner a row is stored with: one that is not known is
// the agent's.
func ownerOrAgent(o Owner) Owner {
	if o.Valid() {
		return o
	}

	return OwnerAgent
}

func nullable(s string) any {
	if s == "" {
		return nil
	}

	return s
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}

	return 0
}

func newID() (string, error) {
	var b [16]byte

	_, err := rand.Read(b[:])
	if err != nil {
		return "", fmt.Errorf("generate rule ID: %w", err)
	}

	return hex.EncodeToString(b[:]), nil
}
