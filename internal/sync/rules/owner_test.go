package rules_test

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hugowetterberg/ladulas/internal/sync/db"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
)

// Decision BM: an ignore rule a person set is not an agent's to overrule.

func rule(t *testing.T, kind rules.Kind, tier rules.Tier, owner rules.Owner, pattern string) rules.Rule {
	t.Helper()

	p, err := rules.ParsePattern(pattern)
	if err != nil {
		t.Fatal(err)
	}

	return rules.Rule{ID: pattern, Kind: kind, Tier: tier, Pattern: p, Owner: owner}
}

func TestAgentNegationDoesNotUndoAPersonsIgnore(t *testing.T) {
	person := func(tier rules.Tier, p string) rules.Rule {
		return rule(t, rules.Ignore, tier, rules.OwnerPerson, p)
	}
	agent := func(tier rules.Tier, p string) rules.Rule {
		return rule(t, rules.Ignore, tier, rules.OwnerAgent, p)
	}

	cases := []struct {
		name     string
		rules    []rules.Rule
		path     string
		isDir    bool
		excluded bool
	}{
		{
			name: "an agent's negation in a narrower tier",
			rules: []rules.Rule{
				person(rules.TierGlobal, "secrets/"),
				agent(rules.TierProject, "!secrets/"),
			},
			path: "secrets", isDir: true, excluded: true,
		},
		{
			name: "a file inside a directory a person excluded",
			rules: []rules.Rule{
				person(rules.TierGlobal, "secrets/"),
				agent(rules.TierProject, "!secrets/"),
				agent(rules.TierProject, "!secrets/key.pem"),
			},
			path: "secrets/key.pem", excluded: true,
		},
		{
			name: "an agent's negation of one file a person's glob ignores",
			rules: []rules.Rule{
				person(rules.TierParent, "*.pem"),
				agent(rules.TierProject, "!deploy/key.pem"),
			},
			path: "deploy/key.pem", excluded: true,
		},
		{
			name: "an agent's negation of what a person's ** ignores",
			rules: []rules.Rule{
				person(rules.TierGlobal, "vault/**"),
				agent(rules.TierProject, "!vault/token"),
			},
			path: "vault/token", excluded: true,
		},
		{
			name: "a person's own negation still re-includes",
			rules: []rules.Rule{
				person(rules.TierGlobal, "*.log"),
				person(rules.TierProject, "!keep.log"),
			},
			path: "keep.log", excluded: false,
		},
		{
			name: "a person's negation after an agent's",
			rules: []rules.Rule{
				person(rules.TierGlobal, "*.log"),
				agent(rules.TierProject, "!keep.log"),
				person(rules.TierProject, "!keep.log"),
			},
			path: "keep.log", excluded: false,
		},
		{
			name: "a person's ignore after their own negation, then an agent's",
			rules: []rules.Rule{
				person(rules.TierGlobal, "!keep.log"),
				person(rules.TierParent, "*.log"),
				agent(rules.TierProject, "!keep.log"),
			},
			path: "keep.log", excluded: true,
		},
		{
			name: "an agent may undo its own ignore",
			rules: []rules.Rule{
				agent(rules.TierGlobal, "build/"),
				agent(rules.TierProject, "!build/"),
			},
			path: "build/out", excluded: false,
		},
		{
			name: "an agent may undo a default",
			rules: append(rules.Defaults(rules.Ignore),
				agent(rules.TierProject, "!node_modules/")),
			path: "node_modules/x/index.js", excluded: false,
		},
		{
			name: "an agent's ignore adds to a person's negation",
			rules: []rules.Rule{
				person(rules.TierGlobal, "!keep.log"),
				agent(rules.TierProject, "keep.log"),
			},
			path: "keep.log", excluded: true,
		},
		{
			name: "an unrelated path",
			rules: []rules.Rule{
				person(rules.TierGlobal, "secrets/"),
				agent(rules.TierProject, "!secrets/"),
			},
			path: "src/main.go", excluded: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := rules.NewMatcher(c.rules)

			got := m.Path(c.path, c.isDir)
			if got.Matched != c.excluded {
				t.Fatalf("%s excluded = %v (%s), want %v", c.path, got.Matched, got, c.excluded)
			}

			e := rules.Engine{Ignore: m}
			if e.Ignored(c.path, c.isDir) != c.excluded {
				t.Fatalf("Ignored disagrees with Path for %s", c.path)
			}
		})
	}

	// The match names the person's rule, and the agent's that it set
	// aside.
	m := rules.NewMatcher([]rules.Rule{
		person(rules.TierGlobal, "secrets/"),
		agent(rules.TierProject, "!secrets/"),
	})

	got := m.Self("secrets", true)
	if !got.Matched || got.Rule.Pattern.Source != "secrets/" ||
		got.Overruled == nil || got.Overruled.Pattern.Source != "!secrets/" {
		t.Fatalf("match: %+v", got)
	}
}

func TestAPersonsDemotionIsNotGuarded(t *testing.T) {
	m := rules.NewMatcher([]rules.Rule{
		rule(t, rules.Demote, rules.TierGlobal, rules.OwnerPerson, "data/"),
		rule(t, rules.Demote, rules.TierProject, rules.OwnerAgent, "!data/"),
	})

	if m.Path("data", true).Matched {
		t.Fatal("an agent's negation of a person's demotion was set aside")
	}
}

func TestOwnerOfActor(t *testing.T) {
	cases := []struct {
		actor   rules.Actor
		trusted bool
		want    rules.Owner
	}{
		{rules.ActorApp, false, rules.OwnerPerson},
		{rules.ActorApp, true, rules.OwnerPerson},
		{rules.ActorApproval, false, rules.OwnerPerson},
		{rules.ActorCLI, true, rules.OwnerPerson},
		{rules.ActorCLI, false, rules.OwnerAgent},
		{rules.ActorLocal, true, rules.OwnerPerson},
		{rules.ActorLocal, false, rules.OwnerAgent},
		{rules.ActorMCP, true, rules.OwnerAgent},
		{rules.ActorMCP, false, rules.OwnerAgent},
		{"something-else", true, rules.OwnerAgent},
	}

	for _, c := range cases {
		if got := rules.OwnerOf(c.actor, c.trusted); got != c.want {
			t.Errorf("%s on a trusted machine %v: %s, want %s", c.actor, c.trusted, got, c.want)
		}
	}

	// A store that was not told is on an agent machine.
	s := rules.NewStore(openDB(t))

	r, err := s.AddBy(t.Context(), rules.ActorCLI, rules.Ignore, rules.Global(), "x")
	if err != nil || r.Owner != rules.OwnerAgent {
		t.Fatalf("the CLI with no tier: %+v, %v", r, err)
	}
}

func TestAnAgentCannotChangeAPersonsIgnoreRule(t *testing.T) {
	ctx := t.Context()
	a := newReplica(t, "aaa")

	r, err := a.store.AddBy(ctx, rules.ActorApp, rules.Ignore, rules.ProjectScope("f", "p"), "secrets/")
	if err != nil {
		t.Fatal(err)
	}

	if r.Owner != rules.OwnerPerson {
		t.Fatalf("the app's rule is %s's", r.Owner)
	}

	_, err = a.store.Update(ctx, rules.ActorMCP, r.ID, "other/")
	if !errors.Is(err, rules.ErrPersonsRule) {
		t.Errorf("edit: %v", err)
	}

	_, err = a.store.Promote(ctx, rules.ActorMCP, r.ID, rules.TierGlobal)
	if !errors.Is(err, rules.ErrPersonsRule) {
		t.Errorf("promote: %v", err)
	}

	err = a.store.DeleteBy(ctx, rules.ActorMCP, r.ID)
	if !errors.Is(err, rules.ErrPersonsRule) {
		t.Errorf("delete: %v", err)
	}

	hs, err := a.store.History(ctx, rules.HistoryFilter{RuleID: r.ID})
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.store.Undo(ctx, rules.ActorMCP, hs[0].ID)
	if !errors.Is(err, rules.ErrPersonsRule) {
		t.Errorf("undo: %v", err)
	}

	// The refusal tells the agent where a person can change it.
	if !errors.Is(err, rules.ErrPersonsRule) || !strings.Contains(err.Error(), "Ladulås app") {
		t.Errorf("the refusal does not point at the app: %v", err)
	}

	// The agent may add a negation; it does not re-include anything.
	_, err = a.store.AddBy(ctx, rules.ActorMCP, rules.Ignore, rules.ProjectScope("f", "p"), "!secrets/")
	if err != nil {
		t.Fatal(err)
	}

	e, err := a.store.Engine(ctx, "f", "p")
	if err != nil {
		t.Fatal(err)
	}

	if !e.Ignored("secrets/key.pem", false) {
		t.Error("an agent's negation re-included what a person ignores")
	}

	// A person may still change it, and the rule stays unchanged.
	got, err := a.store.Get(ctx, r.ID)
	if err != nil || got.Pattern.Source != "secrets/" {
		t.Fatalf("the rule after the refusals: %+v, %v", got, err)
	}

	_, err = a.store.Update(ctx, rules.ActorCLI, r.ID, "secret/")
	if err != nil {
		t.Errorf("the CLI on a trusted machine: %v", err)
	}
}

func TestAgentsMayChangeAPersonsDemotionAndApproval(t *testing.T) {
	ctx := t.Context()
	a := newReplica(t, "aaa")

	dem, err := a.store.AddBy(ctx, rules.ActorApp, rules.Demote, rules.Global(), "data/")
	if err != nil {
		t.Fatal(err)
	}

	app, err := a.store.AddBy(ctx, rules.ActorApp, rules.Approve, rules.ProjectScope("f", "p"), "big.bin")
	if err != nil {
		t.Fatal(err)
	}

	got, err := a.store.Update(ctx, rules.ActorMCP, dem.ID, "cache/")
	if err != nil || got.Owner != rules.OwnerAgent {
		t.Errorf("an agent's edit of a person's demotion: %+v, %v", got, err)
	}

	err = a.store.DeleteBy(ctx, rules.ActorMCP, app.ID)
	if err != nil {
		t.Errorf("an agent's delete of a person's approval: %v", err)
	}
}

func TestTheCLIOnAnAgentMachineIsTheAgent(t *testing.T) {
	ctx := t.Context()
	b := newAgentReplica(t, "bbb")

	r, err := b.store.AddBy(ctx, rules.ActorCLI, rules.Ignore, rules.Global(), "*.tmp")
	if err != nil || r.Owner != rules.OwnerAgent {
		t.Fatalf("the CLI's rule: %+v, %v", r, err)
	}

	_, err = b.store.Protect(ctx, rules.ActorCLI, r.ID)
	if !errors.Is(err, rules.ErrNotAPerson) {
		t.Errorf("the CLI protected a rule on an agent machine: %v", err)
	}

	p, err := b.store.AddBy(ctx, rules.ActorApp, rules.Ignore, rules.Global(), "secrets/")
	if err != nil {
		t.Fatal(err)
	}

	_, err = b.store.Update(ctx, rules.ActorCLI, p.ID, "x/")
	if !errors.Is(err, rules.ErrPersonsRule) {
		t.Errorf("the CLI on an agent machine edited a person's rule: %v", err)
	}
}

func TestProtect(t *testing.T) {
	ctx := t.Context()
	a := newReplica(t, "aaa")

	r, err := a.store.AddBy(ctx, rules.ActorMCP, rules.Ignore, rules.Global(), ".env")
	if err != nil || r.Owner != rules.OwnerAgent {
		t.Fatalf("add: %+v, %v", r, err)
	}

	_, err = a.store.Protect(ctx, rules.ActorMCP, r.ID)
	if !errors.Is(err, rules.ErrNotAPerson) {
		t.Errorf("MCP protected a rule: %v", err)
	}

	got, err := a.store.Protect(ctx, rules.ActorApp, r.ID)
	if err != nil || got.Owner != rules.OwnerPerson {
		t.Fatalf("protect: %+v, %v", got, err)
	}

	err = a.store.DeleteBy(ctx, rules.ActorMCP, r.ID)
	if !errors.Is(err, rules.ErrPersonsRule) {
		t.Errorf("MCP deleted a protected rule: %v", err)
	}

	// The protection is in the history, and is not undone: a person's
	// rule is not handed back to the agents.
	hs, err := a.store.History(ctx, rules.HistoryFilter{RuleID: r.ID})
	if err != nil {
		t.Fatal(err)
	}

	if len(hs) != 2 || hs[0].Before.Owner != rules.OwnerAgent || hs[0].After.Owner != rules.OwnerPerson {
		t.Fatalf("history: %+v", hs)
	}

	_, err = a.store.Undo(ctx, rules.ActorApp, hs[0].ID)
	if !errors.Is(err, rules.ErrUnprotect) {
		t.Errorf("undoing the protection: %v", err)
	}

	// Protecting it again changes nothing.
	again, err := a.store.Protect(ctx, rules.ActorApp, r.ID)
	if err != nil || again.Version.Compare(got.Version) != rules.Equal {
		t.Errorf("protecting twice: %+v, %v", again, err)
	}
}

// The replica path: what an agent machine sends.

func TestAnAgentMachinesChangeToAPersonsRuleIsRefused(t *testing.T) {
	ctx := t.Context()
	a, b := newReplica(t, "aaa"), newAgentReplica(t, "bbb")

	r, err := a.store.AddBy(ctx, rules.ActorApp, rules.Ignore, rules.ProjectScope("f", "p"), "secrets/")
	if err != nil {
		t.Fatal(err)
	}

	b.pull(a)

	// The agent machine believes the trusted machine.
	got, err := b.store.Get(ctx, r.ID)
	if err != nil || got.Owner != rules.OwnerPerson {
		t.Fatalf("on the agent machine: %+v, %v", got, err)
	}

	// Anything running there can still write its own database, as the
	// app (a person, locally): an edit, a delete and a negation.
	b.tick(1)

	_, err = b.store.Update(ctx, rules.ActorApp, r.ID, "nothing-here/")
	if err != nil {
		t.Fatal(err)
	}

	res := a.pull(b)
	if res.Refused != 1 || res.Applied != 0 {
		t.Fatalf("the edit: %+v", res)
	}

	err = b.store.DeleteBy(ctx, rules.ActorApp, r.ID)
	if err != nil {
		t.Fatal(err)
	}

	res = a.pull(b)
	if res.Refused != 1 || res.Applied != 0 {
		t.Fatalf("the delete: %+v", res)
	}

	neg, err := b.store.AddBy(ctx, rules.ActorApp, rules.Ignore, rules.ProjectScope("f", "p"), "!secrets/")
	if err != nil || neg.Owner != rules.OwnerPerson {
		t.Fatalf("the negation on the agent machine: %+v, %v", neg, err)
	}

	res = a.pull(b)
	if res.Applied != 1 {
		t.Fatalf("the negation: %+v", res)
	}

	// On the trusted machine: the person's rule as it was, the
	// negation the agent's whatever it said, and the path still ignored.
	got, err = a.store.Get(ctx, r.ID)
	if err != nil || got.Pattern.Source != "secrets/" || got.Owner != rules.OwnerPerson {
		t.Fatalf("the person's rule on the trusted machine: %+v, %v", got, err)
	}

	gotNeg, err := a.store.Get(ctx, neg.ID)
	if err != nil || gotNeg.Owner != rules.OwnerAgent {
		t.Fatalf("the forged person's negation: %+v, %v", gotNeg, err)
	}

	e, err := a.store.Engine(ctx, "f", "p")
	if err != nil {
		t.Fatal(err)
	}

	if !e.Ignored("secrets/id_ed25519", false) {
		t.Fatal("the trusted machine would send what a person ignores")
	}

	// The refusals are not in the trusted machine's history.
	hs, err := a.store.History(ctx, rules.HistoryFilter{RuleID: r.ID})
	if err != nil || len(hs) != 1 {
		t.Fatalf("history: %+v, %v", hs, err)
	}
}

func TestAForgedPersonFromAnAgentMachineIsTheAgents(t *testing.T) {
	ctx := t.Context()
	a, b := newReplica(t, "aaa"), newAgentReplica(t, "bbb")

	r, err := b.store.AddBy(ctx, rules.ActorApp, rules.Ignore, rules.Global(), "build/")
	if err != nil || r.Owner != rules.OwnerPerson {
		t.Fatalf("add: %+v, %v", r, err)
	}

	// The row says person on the wire.
	rows, _, _, err := b.store.RowsAfter(ctx, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].Owner != rules.OwnerPerson {
		t.Fatalf("rows: %+v, %v", rows, err)
	}

	a.pull(b)

	got, err := a.store.Get(ctx, r.ID)
	if err != nil || got.Owner != rules.OwnerAgent {
		t.Fatalf("on the trusted machine: %+v, %v", got, err)
	}

	// So MCP there may delete it.
	err = a.store.DeleteBy(ctx, rules.ActorMCP, r.ID)
	if err != nil {
		t.Fatal(err)
	}

	// A trusted machine whose row names no owner is believed no more.
	c := newReplica(t, "ccc")

	unknown := rows[0]
	unknown.ID = "unknown-owner"
	unknown.Owner = ""

	res, err := c.store.Merge(ctx, "aaa", true, []rules.Row{unknown})
	if err != nil || res.Applied != 1 {
		t.Fatalf("merge: %+v, %v", res, err)
	}

	got, err = c.store.Get(ctx, "unknown-owner")
	if err != nil || got.Owner != rules.OwnerAgent {
		t.Fatalf("a row with no owner: %+v, %v", got, err)
	}
}

func TestAPersonsRulePassedOnByAnAgentMachine(t *testing.T) {
	ctx := t.Context()
	a, b, c := newReplica(t, "aaa"), newAgentReplica(t, "bbb"), newReplica(t, "ccc")

	r, err := c.store.AddBy(ctx, rules.ActorApp, rules.Ignore, rules.Global(), ".ssh/")
	if err != nil {
		t.Fatal(err)
	}

	// The agent machine passes it on to a before c does: a takes it for
	// the agent's, and MCP on a edits it.
	b.pull(c)
	a.pull(b)

	got, err := a.store.Get(ctx, r.ID)
	if err != nil || got.Owner != rules.OwnerAgent {
		t.Fatalf("passed on: %+v, %v", got, err)
	}

	a.tick(1)

	_, err = a.store.Update(ctx, rules.ActorMCP, r.ID, ".ssh/known_hosts")
	if err != nil {
		t.Fatal(err)
	}

	// The trusted machine that made it says it is a person's, and that
	// wins over a's agent's copy, newer as that is.
	res := a.pull(c)
	if res.Applied != 1 {
		t.Fatalf("from the trusted machine: %+v", res)
	}

	got, err = a.store.Get(ctx, r.ID)
	if err != nil || got.Owner != rules.OwnerPerson || got.Pattern.Source != ".ssh/" {
		t.Fatalf("after the trusted machine's word: %+v, %v", got, err)
	}

	// And the three agree.
	for range 3 {
		b.pull(a)
		c.pull(a)
		a.pull(b)
		a.pull(c)
		b.pull(c)
	}

	for _, m := range []*replica{a, b, c} {
		got, err := m.store.Get(ctx, r.ID)
		if err != nil || got.Owner != rules.OwnerPerson || got.Pattern.Source != ".ssh/" {
			t.Errorf("%s: %+v, %v", m.name, got, err)
		}
	}
}

func TestAnAgentMachinesSameRuleMergesItsVersion(t *testing.T) {
	ctx := t.Context()
	a, b := newReplica(t, "aaa"), newAgentReplica(t, "bbb")

	r, err := a.store.AddBy(ctx, rules.ActorApp, rules.Ignore, rules.Global(), "secrets/")
	if err != nil {
		t.Fatal(err)
	}

	b.pull(a)

	// The agent machine re-saves it unchanged, under a version of its own.
	_, err = b.store.Update(ctx, rules.ActorApp, r.ID, "secrets/")
	if err != nil {
		t.Fatal(err)
	}

	res := a.pull(b)
	if res.Merged != 1 || res.Refused != 0 {
		t.Fatalf("merge: %+v", res)
	}

	got, err := a.store.Get(ctx, r.ID)
	if err != nil || got.Owner != rules.OwnerPerson || got.Version["bbb"] == 0 {
		t.Fatalf("after the merge: %+v, %v", got, err)
	}
}

func TestRulesAtMigrationAreAPersons(t *testing.T) {
	ctx := t.Context()

	// The schema before owners, with a rule in it.
	before := fstest.MapFS{}

	err := fs.WalkDir(db.Migrations(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(path) >= "20261214090000" {
			return err
		}

		b, err := fs.ReadFile(db.Migrations(), path)
		if err != nil {
			return err
		}

		before[path] = &fstest.MapFile{Data: b}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "sync.db")

	conn, _, err := db.Open(ctx, path, db.OpenOptions{Migrations: before})
	if err != nil {
		t.Fatal(err)
	}

	_, err = conn.ExecContext(ctx, `
INSERT INTO rule(id, kind, tier, position, pattern, created_at, version, seq)
VALUES ('old', 'ignore', 'global', 1, 'secrets/', '2026-12-01T00:00:00Z', '{"aaa":1}', 1)`)
	if err != nil {
		t.Fatal(err)
	}

	_ = conn.Close()

	conn, _, err = db.Open(ctx, path, db.OpenOptions{
		MigrateOptions: db.MigrateOptions{BackupDir: t.TempDir()},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	got, err := rules.NewStore(conn).Get(ctx, "old")
	if err != nil || got.Owner != rules.OwnerPerson {
		t.Fatalf("a rule from before owners: %+v, %v", got, err)
	}

	err = rules.NewStore(conn).DeleteBy(ctx, rules.ActorMCP, "old")
	if !errors.Is(err, rules.ErrPersonsRule) {
		t.Errorf("MCP deleted a rule from before owners: %v", err)
	}
}
