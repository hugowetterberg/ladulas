package rules_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
)

// replica is one machine's rule store, with a clock the test moves.
type replica struct {
	t     *testing.T
	name  string
	db    *sql.DB
	store *rules.Store
	clock time.Time
	// cursor is how far the other replicas have pulled from this one.
	pulled map[string]int64
	// agent is an agent machine: its CLI is the agent, and the others
	// merge its rows as an agent machine's.
	agent bool
}

// newReplica is a trusted machine's store.
func newReplica(t *testing.T, id string, opts ...rules.Option) *replica {
	t.Helper()

	return openReplica(t, id, false, opts...)
}

// newAgentReplica is an agent machine's store.
func newAgentReplica(t *testing.T, id string, opts ...rules.Option) *replica {
	t.Helper()

	return openReplica(t, id, true, opts...)
}

func openReplica(t *testing.T, id string, agent bool, opts ...rules.Option) *replica {
	t.Helper()

	r := &replica{
		t: t, name: id, db: openDB(t),
		clock:  time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
		pulled: make(map[string]int64),
		agent:  agent,
	}

	r.store = rules.NewStore(r.db, append([]rules.Option{
		rules.WithSelf(id),
		rules.WithClock(func() time.Time { return r.clock }),
		rules.WithMachineTrusted(func() bool { return !agent }),
	}, opts...)...)

	return r
}

func (r *replica) tick(d time.Duration) { r.clock = r.clock.Add(d) }

// pull merges everything src changed since r last pulled from it.
func (r *replica) pull(src *replica) rules.MergeResult {
	r.t.Helper()

	ctx := r.t.Context()

	rows, upTo, more, err := src.store.RowsAfter(ctx, src.pulled[r.name], 1000)
	if err != nil || more {
		r.t.Fatalf("rows after: %v (more %v)", err, more)
	}

	res, err := r.store.Merge(ctx, src.name, !src.agent, rows)
	if err != nil {
		r.t.Fatalf("%s merges from %s: %v", r.name, src.name, err)
	}

	src.pulled[r.name] = upTo

	return res
}

func sync2(a, b *replica) {
	for range 3 {
		b.pull(a)
		a.pull(b)
	}
}

// patterns lists the live rules of a replica as "kind tier pattern".
func (r *replica) patterns() map[string]string {
	r.t.Helper()

	all, err := r.store.ListAll(r.t.Context(), "")
	if err != nil {
		r.t.Fatal(err)
	}

	out := make(map[string]string)

	for _, sr := range all {
		out[sr.ID] = string(sr.Kind) + " " + string(sr.Scope.Tier) + " " + sr.Pattern.Source
	}

	return out
}

func sameRules(t *testing.T, a, b *replica) map[string]string {
	t.Helper()

	pa, pb := a.patterns(), b.patterns()

	if len(pa) != len(pb) {
		t.Fatalf("%s has %v, %s has %v", a.name, pa, b.name, pb)
	}

	for id, p := range pa {
		if pb[id] != p {
			t.Fatalf("rule %s: %s has %q, %s has %q", id, a.name, p, b.name, pb[id])
		}
	}

	return pa
}

func TestEditReplicates(t *testing.T) {
	ctx := t.Context()
	a, b := newReplica(t, "aaa"), newReplica(t, "bbb")

	r, err := a.store.AddBy(ctx, "cli", rules.Ignore, rules.Global(), "*.log")
	if err != nil {
		t.Fatal(err)
	}

	res := b.pull(a)
	if res.Applied != 1 {
		t.Fatalf("merge: %+v", res)
	}

	if got := sameRules(t, a, b)[r.ID]; got != "ignore global *.log" {
		t.Fatalf("replicated rule: %q", got)
	}

	a.tick(time.Second)

	_, err = a.store.Update(ctx, "cli", r.ID, "*.tmp")
	if err != nil {
		t.Fatal(err)
	}

	b.pull(a)

	if got := sameRules(t, a, b)[r.ID]; got != "ignore global *.tmp" {
		t.Fatalf("edited rule: %q", got)
	}

	// Pulling back what b merged changes nothing on a.
	res = a.pull(b)
	if res.Applied != 0 || res.Merged != 0 {
		t.Fatalf("echo merged: %+v", res)
	}

	err = a.store.Delete(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}

	b.pull(a)

	if len(sameRules(t, a, b)) != 0 {
		t.Fatal("deletion did not replicate")
	}

	e, err := b.store.Engine(ctx, "f", "p")
	if err != nil {
		t.Fatal(err)
	}

	if e.Ignored("x.tmp", false) {
		t.Error("deleted rule still applies")
	}

	// The peer's changes are in b's history, as coming from a.
	hs, err := b.store.History(ctx, rules.HistoryFilter{})
	if err != nil {
		t.Fatal(err)
	}

	want := []rules.Action{rules.ActionDelete, rules.ActionEdit, rules.ActionAdd}
	if len(hs) != len(want) {
		t.Fatalf("history: %+v", hs)
	}

	for i, h := range hs {
		if h.Action != want[i] || h.Source != rules.SourcePeer || h.Actor != "aaa" {
			t.Errorf("history %d: %+v", i, h)
		}
	}
}

func TestConcurrentEditsConverge(t *testing.T) {
	ctx := t.Context()

	cases := []struct {
		name string
		// edit makes concurrent changes on a and b to rule id.
		edit func(t *testing.T, a, b *replica, id string)
		want string
	}{
		{
			name: "newer edit wins",
			edit: func(t *testing.T, a, b *replica, id string) { //nolint:thelper // A case body, not a helper.
				mustUpdate(t, a, id, "from-a")
				b.tick(time.Second)
				mustUpdate(t, b, id, "from-b")
			},
			want: "ignore global from-b",
		},
		{
			name: "newer edit wins the other way",
			edit: func(t *testing.T, a, b *replica, id string) { //nolint:thelper // A case body, not a helper.
				a.tick(time.Second)
				mustUpdate(t, a, id, "from-a")
				mustUpdate(t, b, id, "from-b")
			},
			want: "ignore global from-a",
		},
		{
			name: "equal times go to the higher peer ID",
			edit: func(t *testing.T, a, b *replica, id string) { //nolint:thelper // A case body, not a helper.
				mustUpdate(t, a, id, "from-a")
				mustUpdate(t, b, id, "from-b")
			},
			want: "ignore global from-b",
		},
		{
			name: "an edit beats a newer delete",
			edit: func(t *testing.T, a, b *replica, id string) { //nolint:thelper // A case body, not a helper.
				mustUpdate(t, a, id, "from-a")
				b.tick(time.Hour)

				err := b.store.Delete(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
			},
			want: "ignore global from-a",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, b := newReplica(t, "aaa"), newReplica(t, "bbb")

			r, err := a.store.Add(ctx, rules.Ignore, rules.Global(), "*.log")
			if err != nil {
				t.Fatal(err)
			}

			sync2(a, b)

			c.edit(t, a, b, r.ID)
			sync2(a, b)

			got := sameRules(t, a, b)
			if got[r.ID] != c.want {
				t.Errorf("converged on %q, want %q", got[r.ID], c.want)
			}

			ra, err := a.store.Get(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}

			rb, err := b.store.Get(ctx, r.ID)
			if err != nil {
				t.Fatal(err)
			}

			if ra.Version.Compare(rb.Version) != rules.Equal {
				t.Errorf("versions differ: %v and %v", ra.Version, rb.Version)
			}
		})
	}
}

func mustUpdate(t *testing.T, r *replica, id, pattern string) {
	t.Helper()

	_, err := r.store.Update(t.Context(), "cli", id, pattern)
	if err != nil {
		t.Fatal(err)
	}
}

func TestTombstoneOrderAcrossThreePeers(t *testing.T) {
	ctx := t.Context()
	a, b, c := newReplica(t, "aaa"), newReplica(t, "bbb"), newReplica(t, "ccc")

	r, err := a.store.Add(ctx, rules.Ignore, rules.Global(), "*.log")
	if err != nil {
		t.Fatal(err)
	}

	b.pull(a)

	err = b.store.Delete(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}

	// c hears of the deletion from b before it hears of the rule from a:
	// the tombstone keeps the rule from coming back.
	c.pull(b)
	c.pull(a)

	if len(c.patterns()) != 0 {
		t.Fatalf("deleted rule came back: %v", c.patterns())
	}

	a.pull(b)

	if len(a.patterns()) != 0 {
		t.Fatalf("deletion did not reach a: %v", a.patterns())
	}

	// Released once acknowledged, the tombstone is gone for good.
	n, err := c.store.ReleaseTombstones(ctx, 1<<62)
	if err != nil || n != 1 {
		t.Fatalf("released %d: %v", n, err)
	}
}

func TestUndo(t *testing.T) {
	ctx := t.Context()
	a, b := newReplica(t, "aaa"), newReplica(t, "bbb")

	r, err := a.store.AddBy(ctx, "mcp", rules.Ignore, rules.ProjectScope("f", "p"), "build/")
	if err != nil {
		t.Fatal(err)
	}

	sync2(a, b)

	a.tick(time.Second)
	mustUpdate(t, a, r.ID, "dist/")

	sync2(a, b)

	// b undoes a's edit, from its own history.
	hs, err := b.store.History(ctx, rules.HistoryFilter{RuleID: r.ID})
	if err != nil {
		t.Fatal(err)
	}

	if len(hs) != 2 || hs[0].Action != rules.ActionEdit {
		t.Fatalf("history: %+v", hs)
	}

	b.tick(2 * time.Second)

	undo, err := b.store.Undo(ctx, "app", hs[0].ID)
	if err != nil {
		t.Fatal(err)
	}

	if undo.Action != rules.ActionUndo || undo.Undoes != hs[0].ID {
		t.Fatalf("undo entry: %+v", undo)
	}

	_, err = b.store.Undo(ctx, "app", hs[0].ID)
	if !errors.Is(err, rules.ErrAlreadyUndone) {
		t.Errorf("second undo: %v", err)
	}

	sync2(a, b)

	if got := sameRules(t, a, b)[r.ID]; got != "ignore project build/" {
		t.Fatalf("after undoing the edit: %q", got)
	}

	// Undoing the add deletes the rule everywhere, and undoing that
	// deletion brings it back, also after its tombstone is released.
	hs, err = a.store.History(ctx, rules.HistoryFilter{RuleID: r.ID})
	if err != nil {
		t.Fatal(err)
	}

	add := hs[len(hs)-1]
	if add.Action != rules.ActionAdd {
		t.Fatalf("oldest change: %+v", add)
	}

	_, err = a.store.Undo(ctx, "app", add.ID)
	if err != nil {
		t.Fatal(err)
	}

	sync2(a, b)

	if len(sameRules(t, a, b)) != 0 {
		t.Fatal("undoing the add did not delete the rule")
	}

	_, err = a.store.ReleaseTombstones(ctx, 1<<62)
	if err != nil {
		t.Fatal(err)
	}

	_, err = b.store.ReleaseTombstones(ctx, 1<<62)
	if err != nil {
		t.Fatal(err)
	}

	hs, err = a.store.History(ctx, rules.HistoryFilter{RuleID: r.ID, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}

	_, err = a.store.Undo(ctx, "app", hs[0].ID)
	if err != nil {
		t.Fatal(err)
	}

	sync2(a, b)

	if got := sameRules(t, a, b)[r.ID]; got != "ignore project build/" {
		t.Fatalf("after undoing the deletion: %q", got)
	}

	// A change that a later one has overtaken cannot be undone.
	mustUpdate(t, a, r.ID, "out/")

	_, err = a.store.Undo(ctx, "app", undo.ID)
	if !errors.Is(err, rules.ErrUndoStale) {
		t.Errorf("stale undo: %v", err)
	}
}

func TestApprovalsAreProjectRules(t *testing.T) {
	s := newReplica(t, "aaa").store

	_, err := s.Add(t.Context(), rules.Approve, rules.Global(), "*.bin")
	if !errors.Is(err, rules.ErrInvalidRule) {
		t.Errorf("global approval: %v", err)
	}

	_, err = s.Add(t.Context(), rules.Approve, rules.ProjectScope("f", "p"), "*.bin")
	if err != nil {
		t.Error(err)
	}
}

func TestLargeFileGateAndRelease(t *testing.T) {
	ctx := t.Context()
	r := newReplica(t, "aaa", rules.WithLargeFileLimit(1000))
	ix := index.New(r.db)

	f, err := ix.AddFolder(ctx, "f", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	p, err := ix.Project(ctx, f.ID, "p")
	if err != nil {
		t.Fatal(err)
	}

	err = ix.Apply(ctx, p.ID, []index.Change{
		{Entry: index.Entry{Path: "small.bin", Kind: index.File, Size: 10, Hash: []byte{1}}, ContentChanged: true},
		{Entry: index.Entry{Path: "data/a.parquet", Kind: index.File, Size: 5000, Hash: []byte{2}}, ContentChanged: true},
		{Entry: index.Entry{Path: "data/b.csv", Kind: index.File, Size: 5000, Hash: []byte{3}}, ContentChanged: true},
		{
			Entry:          index.Entry{Path: ".git/objects/pack/x.pack", Kind: index.File, Size: 5000, Hash: []byte{4}},
			ContentChanged: true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	pending := func() []string {
		t.Helper()

		files, err := r.store.PendingLargeFiles(ctx, "", "")
		if err != nil {
			t.Fatal(err)
		}

		var out []string

		for _, f := range files {
			out = append(out, f.Path)
		}

		return out
	}

	if got := pending(); len(got) != 2 || got[0] != "data/a.parquet" || got[1] != "data/b.csv" {
		t.Fatalf("pending: %v", got)
	}

	before, err := ix.Entry(ctx, p.ID, "data/a.parquet")
	if err != nil {
		t.Fatal(err)
	}

	other, err := ix.Entry(ctx, p.ID, "data/b.csv")
	if err != nil {
		t.Fatal(err)
	}

	_, err = r.store.Add(ctx, rules.Approve, rules.ProjectScope("f", "p"), "data/*.parquet")
	if err != nil {
		t.Fatal(err)
	}

	if got := pending(); len(got) != 1 || got[0] != "data/b.csv" {
		t.Fatalf("pending after approval: %v", got)
	}

	after, err := ix.Entry(ctx, p.ID, "data/a.parquet")
	if err != nil {
		t.Fatal(err)
	}

	if after.Seq <= before.Seq {
		t.Error("an approved file did not get a new sequence number")
	}

	still, err := ix.Entry(ctx, p.ID, "data/b.csv")
	if err != nil {
		t.Fatal(err)
	}

	if still.Seq != other.Seq {
		t.Error("a file the approval does not cover was touched")
	}

	g, err := r.store.LargeFileGate(ctx, "f", "p")
	if err != nil {
		t.Fatal(err)
	}

	if g.Withheld("data/a.parquet", 5000) || !g.Withheld("data/b.csv", 5000) ||
		g.Withheld("small.bin", 10) || g.Withheld(".git/objects/pack/x.pack", 5000) {
		t.Error("gate decides wrongly")
	}
}

func TestStampsRowsFromBeforeReplication(t *testing.T) {
	ctx := t.Context()
	r := newReplica(t, "aaa")

	_, err := r.db.ExecContext(ctx, `
INSERT INTO rule(id, kind, tier, position, pattern, created_at)
VALUES ('old', 'ignore', 'global', 1, '*.bak', '2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}

	n, err := r.store.Stamp(ctx)
	if err != nil || n != 1 {
		t.Fatalf("stamped %d: %v", n, err)
	}

	rows, _, _, err := r.store.RowsAfter(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 1 || rows[0].Version["aaa"] == 0 || rows[0].Seq == 0 {
		t.Fatalf("stamped rows: %+v", rows)
	}

	b := newReplica(t, "bbb")
	b.pull(r)

	if b.patterns()["old"] != "ignore global *.bak" {
		t.Fatalf("old rule did not replicate: %v", b.patterns())
	}
}
