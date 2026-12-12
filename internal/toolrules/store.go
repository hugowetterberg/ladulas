package toolrules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// FileName is the tool rules' database, in the daemon's data directory beside
// the store whose data key signs its rows (decision BP).
const FileName = "rules.db"

// LegacyFileName is the JSON file the rules were kept in until decision BP,
// beside policy.json in the configuration directory. It is imported at the
// first unlock that finds it and renamed with ImportedSuffix.
const LegacyFileName = "tools.json"

// ImportedSuffix is added to tools.json once its rules are in the database.
const ImportedSuffix = ".imported"

// KeyLabel is what the rules' MAC key is derived from the data key under.
const KeyLabel = "ladulas tool rules v1"

// ErrNotLoaded is a write while no rules are loaded: the store is sealed, and
// a rule cannot be signed without its key.
var ErrNotLoaded = errors.New("the tool rules are not loaded while the store is sealed")

// Document is the rules as JSON: what `ladulas rules export` writes and
// `ladulas rules import` reads, and what tools.json was. It is docat's
// rules.json with one setting beside the list, so that a docat rule file
// reads as one of these as it is.
type Document struct {
	ReadOnlyAutoApprove bool   `json:"read_only_auto_approve,omitempty"`
	Rules               []Rule `json:"rules"`
}

// ParseDocument reads a Document, refusing a field it does not know and a
// rule that does not validate: a file somebody hand-wrote is read strictly,
// because a typo that quietly drops a condition widens a rule.
func ParseDocument(data []byte, origin string) (Document, error) {
	var doc Document

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&doc); err != nil {
		return Document{}, fmt.Errorf("decode the tool rules in %s: %w", origin, err)
	}

	for i := range doc.Rules {
		doc.Rules[i].Source = SourceOperator
		doc.Rules[i].Origin = origin

		if err := doc.Rules[i].Validate(); err != nil {
			return Document{}, fmt.Errorf("tool rules in %s: %w", origin, err)
		}
	}

	return doc, nil
}

// Encode writes the document as indented JSON.
func (d Document) Encode() ([]byte, error) {
	if d.Rules == nil {
		d.Rules = []Rule{}
	}

	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode the tool rules: %w", err)
	}

	return append(data, '\n'), nil
}

// Store is the tool rules in force and the database they are kept in.
// ladulasd owns it: the front ends change it through the control socket, and
// nothing else writes the database.
//
// Every row is signed with a key derived from the store's data key, so the
// rules are loaded at the unlock and dropped at the seal: a sealed instance
// has no rules, and no engine to ask them either (decision BP).
type Store struct {
	path   string
	legacy string
	db     *rulesDB

	mu         sync.Mutex
	key        []byte
	set        *Ruleset
	readOnly   bool
	problems   []Problem
	intact     bool
	failClosed []string
	onChange   func()
	strict     func(vaultAddr string, refs []string) []string
}

// OnChange sets what is called after the rules in force change: a save, a
// delete, the read-only setting, an import, a load or a reload. It is how
// the engine comes to look at the requests already waiting again (decision
// BC). It is called with no lock held, so it may evaluate against the store.
func (s *Store) OnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.onChange = fn
}

func (s *Store) changed() {
	s.mu.Lock()
	fn := s.onChange
	s.mu.Unlock()

	if fn != nil {
		fn()
	}
}

// Open opens the database at path, creating it, and remembers legacy as the
// tools.json to import at the first Load that finds it. Nothing is loaded
// until Load is given the key.
//
// A database that cannot be opened is an error, and the store comes back
// anyway, holding no rules: the daemon starts, says why, and asks a person
// about every tool request. Refusing to start over the rules would take
// signing down with them.
func Open(path, legacy string) (*Store, error) {
	s := &Store{path: path, legacy: legacy, set: NewRuleset(), intact: true}

	db, err := openRulesDB(path)
	if err != nil {
		return s, err
	}

	s.db = db

	return s, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}

	return s.db.close()
}

// Path is where the rules are kept.
func (s *Store) Path() string {
	return s.path
}

// Load puts the rules in force with the key derived from the data key: it
// imports tools.json if there is one, then reads every row and believes the
// ones whose MAC verifies. It is called at the unlock.
//
// An import that fails is returned as an error after the database's rules
// are loaded anyway; tools.json is left where it is for the next unlock.
func (s *Store) Load(key []byte) error {
	if s.db == nil {
		return fmt.Errorf("the tool rules database %s is not open", s.path)
	}

	if len(key) == 0 {
		return errors.New("the tool rules need a key")
	}

	s.mu.Lock()
	s.key = bytes.Clone(key)
	s.mu.Unlock()

	importErr := s.importLegacy()

	if err := s.Reload(); err != nil {
		return errors.Join(importErr, err)
	}

	return importErr
}

// Unload drops the key and the rules, at the seal.
func (s *Store) Unload() {
	s.mu.Lock()

	for i := range s.key {
		s.key[i] = 0
	}

	s.key = nil
	s.set = NewRuleset()
	s.readOnly = false
	s.problems = nil
	s.intact = true
	s.failClosed = nil
	s.mu.Unlock()

	s.changed()
}

// Loaded reports whether the rules are in force, which is whether the store
// is unsealed.
func (s *Store) Loaded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.key != nil
}

// Reload reads the database again and verifies every row.
func (s *Store) Reload() error {
	s.mu.Lock()
	err := s.loadLocked()
	s.mu.Unlock()

	if err != nil {
		return err
	}

	s.changed()

	return nil
}

func (s *Store) loadLocked() error {
	if s.key == nil {
		return ErrNotLoaded
	}

	found, err := s.db.load(s.key, s.path)
	if err != nil {
		return err
	}

	s.set = NewRuleset(found.rules...)
	s.readOnly = found.readOnly
	s.problems = found.problems
	s.intact = len(found.problems) == 0
	s.failClosed = found.failClosed

	return nil
}

// importLegacy brings tools.json into the database once and renames it. The
// rules in it were the rules in force, so nothing about them is verified
// beyond their parsing; a rule with the id of one already in the database
// replaces it, since the file is there only if it was never imported or
// somebody put it back on purpose.
func (s *Store) importLegacy() error {
	if s.legacy == "" {
		return nil
	}

	data, err := os.ReadFile(s.legacy)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read the old tool rules: %w", err)
	}

	doc, err := ParseDocument(data, s.legacy)
	if err != nil {
		return fmt.Errorf("%w; it is left where it is and tried again at the next unlock", err)
	}

	s.mu.Lock()
	err = s.loadLocked()
	s.mu.Unlock()

	if err != nil {
		return err
	}

	// Pruned as it is written: an expired allow rule in the file is one
	// nothing would have applied.
	if err := s.write(func(set *Ruleset, readOnly bool) (*Ruleset, bool, error) {
		set.Layer(doc.Rules)

		return set, readOnly || doc.ReadOnlyAutoApprove, nil
	}, time.Now()); err != nil {
		return err
	}

	if err := os.Rename(s.legacy, s.legacy+ImportedSuffix); err != nil {
		return fmt.Errorf("rename %s after importing it: %w", s.legacy, err)
	}

	return nil
}

// Rules is the list in evaluation order.
func (s *Store) Rules() []Rule {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.set.Rules()
}

// ReadOnlyAutoApprove reports whether a request a rule classes read-only is
// approved without asking.
func (s *Store) ReadOnlyAutoApprove() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.readOnly
}

// Ruleset is the rules in force, for the checks a rule editor makes.
func (s *Store) Ruleset() *Ruleset {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.set
}

// Problems are the rows the last load did not believe, and why: a MAC that
// does not verify, a row that is not in the signed set, a rule the set names
// that is not there. Empty when the rules are intact.
func (s *Store) Problems() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]string, 0, len(s.problems))
	for _, p := range s.problems {
		out = append(out, p.Text)
	}

	return out
}

// Problem is one thing the last load did not believe.
type Problem struct {
	// Rule is the row Delete clears it by, empty when no row on disk is
	// the problem — a rule removed outside ladulasd, an unsigned list —
	// which the next write clears instead (Resign).
	Rule string
	Text string
}

// ProblemList is Problems with the row each is about.
func (s *Store) ProblemList() []Problem {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]Problem(nil), s.problems...)
}

// Resign writes the rules in force as they are, which signs their list
// afresh: what clears a problem no row stands for. The rows the last load
// did not believe stay where they are, still reported, until they are
// deleted.
func (s *Store) Resign(now time.Time) error {
	return s.change(func(set *Ruleset, readOnly bool) (*Ruleset, bool, error) {
		return set, readOnly, nil
	}, now)
}

// Save adds a rule, or replaces the one with its id. A rule whose globs do
// not compile is refused here, where the person who wrote it is looking at
// it, rather than left to deny every request later.
func (s *Store) Save(rule Rule, now time.Time) error {
	rule.Source = SourceOperator
	rule.Origin = s.path

	if err := checkRule(rule, now); err != nil {
		return err
	}

	return s.change(func(set *Ruleset, readOnly bool) (*Ruleset, bool, error) {
		set.Layer([]Rule{rule})

		return set, readOnly, nil
	}, now)
}

func checkRule(rule Rule, now time.Time) error {
	if err := rule.Validate(); err != nil {
		return err
	}

	if err := rule.Match.ValidatePatterns(); err != nil {
		return fmt.Errorf("rule %q: %w", rule.ID, err)
	}

	if rule.Expired(now) {
		return fmt.Errorf("rule %q has already expired", rule.ID)
	}

	return nil
}

// Import puts a document's rules in force: in place of every rule and the
// setting, with replace, or added to them and replacing the ones with the
// same ids, leaving the setting alone, without. It is written as one saved
// from a card is, in one transaction, so a document with one bad rule
// changes nothing.
func (s *Store) Import(doc Document, replace bool, now time.Time) error {
	for i := range doc.Rules {
		doc.Rules[i].Source = SourceOperator
		doc.Rules[i].Origin = s.path

		if err := doc.Rules[i].Validate(); err != nil {
			return err
		}

		if err := doc.Rules[i].Match.ValidatePatterns(); err != nil {
			return fmt.Errorf("rule %q: %w", doc.Rules[i].ID, err)
		}
	}

	return s.change(func(set *Ruleset, readOnly bool) (*Ruleset, bool, error) {
		if replace {
			return NewRuleset(doc.Rules...), doc.ReadOnlyAutoApprove, nil
		}

		set.Layer(doc.Rules)

		return set, readOnly, nil
	}, now)
}

// Delete removes the rule with the given id. A row the last load did not
// believe can be deleted too, which is how a reported one is cleared.
func (s *Store) Delete(id string, now time.Time) error {
	return s.change(func(set *Ruleset, readOnly bool) (*Ruleset, bool, error) {
		var (
			kept  []Rule
			found bool
		)

		for _, r := range set.Rules() {
			if r.ID == id {
				found = true

				continue
			}

			kept = append(kept, r)
		}

		if !found {
			removed, err := s.db.deleteRow(id)
			if err != nil {
				return nil, false, err
			}

			if !removed {
				return nil, false, fmt.Errorf("no tool rule is called %q", id)
			}
		}

		return NewRuleset(kept...), readOnly, nil
	}, now)
}

// SetReadOnlyAutoApprove turns read-only auto-approval on or off.
func (s *Store) SetReadOnlyAutoApprove(enabled bool) error {
	return s.change(func(set *Ruleset, _ bool) (*Ruleset, bool, error) {
		return set, enabled, nil
	}, time.Now())
}

// change applies fn to the rules in force, writes the result, loads it back
// and tells whoever is listening.
func (s *Store) change(
	fn func(set *Ruleset, readOnly bool) (*Ruleset, bool, error), now time.Time,
) error {
	if err := s.write(fn, now); err != nil {
		return err
	}

	s.changed()

	return nil
}

// write is change without the announcement. Every write starts from the
// rules in force rather than from the rows on disk, and replaces the rows of
// the rules it was given: a row the last load did not believe is left where
// it is, still reported, rather than adopted into a set it never belonged to
// by somebody saving an unrelated rule (decision BP).
func (s *Store) write(
	fn func(set *Ruleset, readOnly bool) (*Ruleset, bool, error), now time.Time,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.key == nil {
		return ErrNotLoaded
	}

	before := s.set.Rules()

	next, readOnly, err := fn(NewRuleset(before...), s.readOnly)
	if err != nil {
		return err
	}

	next.Prune(now)

	if err := s.db.replace(s.key, before, next.Rules(), readOnly); err != nil {
		return err
	}

	return s.loadLocked()
}

// SetStrictness tells the store which of a request's secret references a
// person must decide whatever a rule says (decision BP): the strict local://
// secrets and Vault paths, the latter at the Vault address the request
// names. Nil is none.
func (s *Store) SetStrictness(fn func(vaultAddr string, refs []string) []string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.strict = fn
}

// Withheld is what a card says when a rule would have allowed a request and
// the rules are not intact.
const Withheld = "the tool rules were changed outside ladulasd, so no rule " +
	"may allow anything until `ladulas doctor` is clean"

// Evaluate implements approval.ToolRules.
func (s *Store) Evaluate(
	msg *ladulasv1.ApprovalRequest, now time.Time,
) (approval.ToolVerdict, error) {
	req, ok := FromApproval(msg)
	if !ok {
		return approval.ToolVerdict{}, nil
	}

	s.mu.Lock()
	set, readOnly, intact, strict := s.set, s.readOnly, s.intact, s.strict
	failClosed := append([]string(nil), s.failClosed...)
	s.mu.Unlock()

	// A deny rule that no longer verifies is still a deny rule somebody
	// wrote: what it would have refused cannot be told, so everything is,
	// as it is when a glob does not compile.
	if len(failClosed) > 0 {
		return approval.ToolVerdict{}, fmt.Errorf(
			"deny rule %s does not verify, so what it refuses cannot be told", failClosed[0])
	}

	class, err := set.Evaluate(req, now)
	if err != nil {
		return approval.ToolVerdict{}, err
	}

	verdict := approval.ToolVerdict{
		Effect:              string(class.Effect),
		Reason:              class.Reason(),
		ReadOnly:            class.ReadOnly(),
		AutoApproveReadOnly: readOnly,
	}

	if class.EffectRule != nil {
		verdict.Rule = class.EffectRule.ID
	}

	if class.ClassRule != nil {
		verdict.ClassRule = class.ClassRule.ID
	}

	// The broker's own word that an MCP call is read-only — the server's
	// readOnly declaration in mcp.json, or a resources/read or prompts/get,
	// which docat classed read-only by default — counts as a class when no
	// rule gave one (decision BG). Only the broker on this machine says it:
	// the engine asks a person about every request that comes from a peer,
	// and an agent machine's request reaches the engine through this
	// machine's broker, which sets the flag from its own configuration.
	if !verdict.ReadOnly && req.Kind == KindMCP && msg.GetToolUse().GetReadOnly() {
		verdict.ReadOnly = true
	}

	// A secret resolution is never read-only: what an approval hands over is
	// the values themselves, and whether the command they are for reads or
	// writes says nothing about that.
	if req.Kind == KindSecrets {
		verdict.ReadOnly = false
		verdict.ClassRule = ""
	}

	// Nor is opening an MCP session whose server is handed secrets
	// (decision BQ): it is no call, and what it hands over is the values.
	if msg.GetToolUse().GetSessionOpen() {
		verdict.ReadOnly = false
		verdict.ClassRule = ""
	}

	// Rows somebody changed outside ladulasd: the deny rules that verify
	// still deny, and nothing allows until a person has looked.
	if !intact {
		verdict.Withheld = Withheld
	}

	// A strict secret is a person's to hand over, every time; deny rules
	// still answer, since refusing needs nobody (decision BP). That holds
	// for the secrets a run or a session opening hands over too.
	if strict != nil {
		refs := append(slices.Clone(req.Refs), req.Handed...)
		if named := strict(req.VaultAddr, refs); len(named) > 0 {
			verdict.Withheld = approval.StrictWarning(named)
		}
	}

	return verdict, nil
}

var _ approval.ToolRules = (*Store)(nil)
