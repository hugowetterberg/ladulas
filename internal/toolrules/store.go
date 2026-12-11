package toolrules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// FileName is the tool rules' file, beside policy.json in the daemon's
// configuration directory.
const FileName = "tools.json"

// document is tools.json: docat's rules.json with one setting beside the
// list, so that a docat rule file reads as one of these as it is.
type document struct {
	ReadOnlyAutoApprove bool   `json:"read_only_auto_approve,omitempty"`
	Rules               []Rule `json:"rules"`
}

// Store is the tool rules in force and the file they are kept in. ladulasd
// owns it: the front ends change it through the control socket, and nothing
// else writes the file.
type Store struct {
	path string

	mu       sync.Mutex
	set      *Ruleset
	readOnly bool
	onChange func()
}

// OnChange sets what is called after the rules in force change: a save, a
// delete, the read-only setting, or a reload. It is how the engine comes to
// look at the requests already waiting again (decision BC). It is called
// with no lock held, so it may evaluate against the store.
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

// Open reads the rules at path. A file that does not exist is no rules and
// read-only auto-approval off, which is the state a new instance starts in.
//
// A file that cannot be read is an error, and the store comes back anyway,
// holding no rules: the daemon starts, says why, and asks a person about
// every tool request until the file is fixed and reloaded. Refusing to start
// over a rule file would take signing down with it.
func Open(path string) (*Store, error) {
	s := &Store{path: path, set: NewRuleset()}

	return s, s.Reload()
}

// Path is where the rules are kept.
func (s *Store) Path() string {
	return s.path
}

// Reload reads the file again. A file that does not parse, or holds a rule
// that does not validate, is refused and the rules in force stay as they
// were.
func (s *Store) Reload() error {
	doc, err := readDocument(s.path)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.set = NewRuleset(doc.Rules...)
	s.readOnly = doc.ReadOnlyAutoApprove
	s.mu.Unlock()

	s.changed()

	return nil
}

func readDocument(path string) (document, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return document{}, nil
	}

	if err != nil {
		return document{}, fmt.Errorf("read the tool rules: %w", err)
	}

	var doc document

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&doc); err != nil {
		return document{}, fmt.Errorf("decode the tool rules in %s: %w", path, err)
	}

	for i := range doc.Rules {
		doc.Rules[i].Source = SourceOperator
		doc.Rules[i].Origin = path

		if err := doc.Rules[i].Validate(); err != nil {
			return document{}, fmt.Errorf("tool rules in %s: %w", path, err)
		}
	}

	return doc, nil
}

// Rules is the list in evaluation order, and ReadOnlyAutoApprove the setting.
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

// Save adds a rule, or replaces the one with its id, and writes the file. A
// rule whose globs do not compile is refused here, where the person who
// wrote it is looking at it, rather than left to deny every request later.
func (s *Store) Save(rule Rule, now time.Time) error {
	rule.Source = SourceOperator
	rule.Origin = s.path

	if err := rule.Validate(); err != nil {
		return err
	}

	if err := rule.Match.ValidatePatterns(); err != nil {
		return fmt.Errorf("rule %q: %w", rule.ID, err)
	}

	if rule.Expired(now) {
		return fmt.Errorf("rule %q has already expired", rule.ID)
	}

	if err := s.save(rule, now); err != nil {
		return err
	}

	s.changed()

	return nil
}

func (s *Store) save(rule Rule, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	doc, err := s.onDisk()
	if err != nil {
		return err
	}

	next := NewRuleset(doc.Rules...)
	next.Layer([]Rule{rule})
	next.Prune(now)

	if err := s.write(next.Rules(), doc.ReadOnlyAutoApprove); err != nil {
		return err
	}

	s.set = next
	s.readOnly = doc.ReadOnlyAutoApprove

	return nil
}

// Delete removes the rule with the given id and writes the file.
func (s *Store) Delete(id string, now time.Time) error {
	if err := s.delete(id, now); err != nil {
		return err
	}

	s.changed()

	return nil
}

func (s *Store) delete(id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	doc, err := s.onDisk()
	if err != nil {
		return err
	}

	var (
		kept  []Rule
		found bool
	)

	for _, r := range NewRuleset(doc.Rules...).Rules() {
		if r.ID == id {
			found = true

			continue
		}

		kept = append(kept, r)
	}

	if !found {
		return fmt.Errorf("no tool rule is called %q", id)
	}

	next := NewRuleset(kept...)
	next.Prune(now)

	if err := s.write(next.Rules(), doc.ReadOnlyAutoApprove); err != nil {
		return err
	}

	s.set = next
	s.readOnly = doc.ReadOnlyAutoApprove

	return nil
}

// SetReadOnlyAutoApprove turns read-only auto-approval on or off and writes
// the file.
func (s *Store) SetReadOnlyAutoApprove(enabled bool) error {
	if err := s.setReadOnlyAutoApprove(enabled); err != nil {
		return err
	}

	s.changed()

	return nil
}

func (s *Store) setReadOnlyAutoApprove(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	doc, err := s.onDisk()
	if err != nil {
		return err
	}

	set := NewRuleset(doc.Rules...)

	if err := s.write(set.Rules(), enabled); err != nil {
		return err
	}

	s.set = set
	s.readOnly = enabled

	return nil
}

// onDisk is the file as it stands, which every write starts from rather
// than from the rules in force: a hand edit that has not been reloaded yet
// is adopted rather than reverted, as the signing budget's write does
// (decision AJ). A file that does not parse is refused rather than
// replaced, because the rules in force are then none and writing them back
// with one rule added would delete every rule somebody wrote by hand —
// deny rules among them — to save one from a screen.
func (s *Store) onDisk() (document, error) {
	doc, err := readDocument(s.path)
	if err != nil {
		return document{}, fmt.Errorf(
			"%w; it is left as it is rather than replaced, so fix it by hand and reload", err)
	}

	return doc, nil
}

// write replaces the file with the given rules, through a file beside it and
// a rename, so that a crash leaves the old rules or the new ones and never
// half of either.
func (s *Store) write(rules []Rule, readOnly bool) error {
	if rules == nil {
		rules = []Rule{}
	}

	data, err := json.MarshalIndent(document{
		ReadOnlyAutoApprove: readOnly,
		Rules:               rules,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the tool rules: %w", err)
	}

	dir := filepath.Dir(s.path)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the configuration directory: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".tools-*.json")
	if err != nil {
		return fmt.Errorf("write the tool rules: %w", err)
	}

	name := tmp.Name()

	if err := writeAndClose(tmp, append(data, '\n')); err != nil {
		return discard(name, err)
	}

	if err := os.Rename(name, s.path); err != nil {
		return discard(name, err)
	}

	return nil
}

// writeAndClose fills the file beside the rules, makes it private, and
// makes sure it is on the disk before it is renamed into place.
func writeAndClose(tmp *os.File, data []byte) error {
	_, err := tmp.Write(data)
	if err != nil {
		return errors.Join(err, tmp.Close())
	}

	if err := tmp.Chmod(0o600); err != nil {
		return errors.Join(err, tmp.Close())
	}

	if err := tmp.Sync(); err != nil {
		return errors.Join(err, tmp.Close())
	}

	return tmp.Close()
}

// discard removes the file beside the rules after a failed write.
func discard(name string, err error) error {
	removeErr := os.Remove(name)
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		err = errors.Join(err, removeErr)
	}

	return fmt.Errorf("write the tool rules: %w", err)
}

// Evaluate implements approval.ToolRules.
func (s *Store) Evaluate(
	msg *ladulasv1.ApprovalRequest, now time.Time,
) (approval.ToolVerdict, error) {
	req, ok := FromApproval(msg)
	if !ok {
		return approval.ToolVerdict{}, nil
	}

	s.mu.Lock()
	set, readOnly := s.set, s.readOnly
	s.mu.Unlock()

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

	return verdict, nil
}

var _ approval.ToolRules = (*Store)(nil)
