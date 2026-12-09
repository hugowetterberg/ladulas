package toolrules

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"
	"time"
)

// File is the on-disk shape of rules.json and of the shipped knowledge
// files: an ordered list.
type File struct {
	Rules []Rule `json:"rules"`
}

// Load reads a rule file from r and stamps every rule with the given source
// and origin, which the TUI shows.
func Load(r io.Reader, source Source, origin string) ([]Rule, error) {
	var f File

	if err := json.NewDecoder(r).Decode(&f); err != nil {
		return nil, fmt.Errorf("decode rule file %s: %w", origin, err)
	}

	for i := range f.Rules {
		f.Rules[i].Source = source
		f.Rules[i].Origin = origin

		if err := f.Rules[i].Validate(); err != nil {
			return nil, fmt.Errorf("rule file %s: %w", origin, err)
		}
	}

	return f.Rules, nil
}

// LoadFile reads a rule file from disk. A file that does not exist is not an
// error and yields no rules, since an operator who has written no rules is
// the normal case.
func LoadFile(path string, source Source) ([]Rule, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, fmt.Errorf("open rule file: %w", err)
	}

	defer func() { _ = f.Close() }()

	return Load(f, source, path)
}

// Save writes rules as a rule file. Only the persisted fields are written;
// [Rule.Source] and [Rule.Origin] are not.
func Save(w io.Writer, rules []Rule) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	if err := enc.Encode(File{Rules: rules}); err != nil {
		return fmt.Errorf("encode rule file: %w", err)
	}

	return nil
}

// Ruleset is the ordered, layered rule list a decision is evaluated
// against. It is safe for concurrent use: the TUI edits it while the
// pipeline reads it.
type Ruleset struct {
	mu    sync.RWMutex
	rules []Rule
}

// NewRuleset returns a ruleset holding the given rules in order.
func NewRuleset(rules ...Rule) *Ruleset {
	return &Ruleset{rules: rules}
}

// Layer adds rules on top of the ones already held. A rule with the same id
// as one already in the set replaces it in place, keeping the original
// position, which is how an operator rule replaces a shipped one.
func (s *Ruleset) Layer(rules []Rule) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, r := range rules {
		replaced := false

		for i := range s.rules {
			if s.rules[i].ID == r.ID {
				s.rules[i] = r
				replaced = true

				break
			}
		}

		if !replaced {
			s.rules = append(s.rules, r)
		}
	}
}

// Rules returns the rules in evaluation order.
func (s *Ruleset) Rules() []Rule {
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]Rule, len(s.rules))
	copy(out, s.rules)

	return out
}

// Rule returns the rule with the given id.
func (s *Ruleset) Rule(id string) (Rule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, r := range s.rules {
		if r.ID == id {
			return r, true
		}
	}

	return Rule{}, false
}

// UniqueID returns base, or base with a numeric suffix, so that it does not
// collide with a rule the set already holds. The TUI proposes an id derived
// from the request and needs one that adds a rule rather than replacing an
// existing one, since layering by id is what replacement means.
func (s *Ruleset) UniqueID(base string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	taken := make(map[string]bool, len(s.rules))

	for _, r := range s.rules {
		taken[r.ID] = true
	}

	if !taken[base] {
		return base
	}

	for n := 2; ; n++ {
		candidate := base + "-" + strconv.Itoa(n)

		if !taken[candidate] {
			return candidate
		}
	}
}

// Prune drops expired rules and returns the ones it dropped, so the caller
// can report them and rewrite rules.json.
func (s *Ruleset) Prune(now time.Time) []Rule {
	s.mu.Lock()
	defer s.mu.Unlock()

	kept := s.rules[:0:0]

	var dropped []Rule

	for _, r := range s.rules {
		if r.Expired(now) {
			dropped = append(dropped, r)

			continue
		}

		kept = append(kept, r)
	}

	s.rules = kept

	return dropped
}

// Evaluate runs the request against the rules and returns what they say.
//
// Deny wins over allow regardless of order, expired rules are skipped, and
// the first matching rule of each sort wins otherwise. Evaluate never
// prompts and never decides on its own: the pipeline in internal/approval
// turns a [Classification] into a decision.
//
// Expired rules are skipped without being removed, so that evaluation does
// not need a write lock and pruning stays something the caller does when it
// is ready to rewrite rules.json. A rule whose glob does not compile fails
// the whole evaluation rather than being skipped: a broken rule is the
// operator's to fix, and guessing which way it would have decided is not
// docat's to do.
func (s *Ruleset) Evaluate(req Request, now time.Time) (Classification, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var (
		class   *Rule
		allow   *Rule
		deny    *Rule
		matched []string
	)

	for i := range s.rules {
		rule := s.rules[i]

		if rule.Expired(now) {
			continue
		}

		ok, err := rule.Match.Matches(req)
		if err != nil {
			return Classification{}, fmt.Errorf("rule %s: %w", rule.ID, err)
		}

		if !ok {
			continue
		}

		matched = append(matched, rule.ID)

		switch rule.Effect {
		case EffectDeny:
			if deny == nil {
				deny = &rule
			}
		case EffectAllow:
			if allow == nil {
				allow = &rule
			}
		}

		if rule.Class != "" && class == nil {
			class = &rule
		}
	}

	c := Classification{Matched: matched}

	switch {
	case deny != nil:
		c.Effect, c.EffectRule = EffectDeny, deny
	case allow != nil:
		c.Effect, c.EffectRule = EffectAllow, allow
	}

	if class != nil {
		c.Class, c.ClassRule = class.Class, class
	}

	return c, nil
}
