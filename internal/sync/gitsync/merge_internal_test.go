package gitsync

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

// fakeHistory is a commit graph: every commit's parents and time. An
// object that is not in it is not a commit.
type fakeHistory struct {
	parents map[string][]string
	times   map[string]int64
}

func (h fakeHistory) commitOf(_ context.Context, oid string) (string, bool, error) {
	_, ok := h.parents[oid]

	return oid, ok, nil
}

func (h fakeHistory) isAncestor(_ context.Context, a, b string) (bool, error) {
	if a == b {
		return true, nil
	}

	for _, p := range h.parents[b] {
		if ok, _ := h.isAncestor(context.Background(), a, p); ok {
			return true, nil
		}
	}

	return false, nil
}

func (h fakeHistory) commitTime(_ context.Context, c string) (int64, error) {
	return h.times[c], nil
}

// oid makes a full object ID out of one character.
func oid(c string) string { return strings.Repeat(c, 40) }

func refs(kv ...string) map[string]string {
	m := make(map[string]string)

	for i := 0; i < len(kv); i += 2 {
		v := kv[i+1]
		if len(v) == 1 {
			v = oid(v)
		}

		m[kv[i]] = v
	}

	return m
}

func apply(local map[string]string, p *plan) map[string]string {
	out := maps.Clone(local)

	for _, u := range p.updates {
		if u.old != local[u.name] && u.old != out[u.name] {
			panic("update of " + u.name + " was decided against another value")
		}

		if u.new == "" {
			delete(out, u.name)
		} else {
			out[u.name] = u.new
		}
	}

	return out
}

func TestMergeRefs(t *testing.T) {
	// a - b - c
	//      \- d      (d is newer than c)
	h := fakeHistory{
		parents: map[string][]string{
			oid("a"): nil, oid("b"): {oid("a")}, oid("c"): {oid("b")}, oid("d"): {oid("b")},
		},
		times: map[string]int64{oid("a"): 1, oid("b"): 2, oid("c"): 3, oid("d"): 4},
	}

	const main = "refs/heads/main"

	tests := []struct {
		name                string
		base, local, remote map[string]string
		want                map[string]string
		wantBase            map[string]string
		conflicts           int
	}{
		{
			name:  "nothing changed",
			base:  refs(main, "b"),
			local: refs(main, "b"), remote: refs(main, "b"),
			want: refs(main, "b"), wantBase: refs(main, "b"),
		},
		{
			name:  "the peer moved it",
			base:  refs(main, "b"),
			local: refs(main, "b"), remote: refs(main, "c"),
			want: refs(main, "c"), wantBase: refs(main, "c"),
		},
		{
			name:  "this machine moved it",
			base:  refs(main, "b"),
			local: refs(main, "c"), remote: refs(main, "b"),
			want: refs(main, "c"), wantBase: refs(main, "b"),
		},
		{
			name:  "the peer rewound it, which only a base can tell from being behind",
			base:  refs(main, "c"),
			local: refs(main, "c"), remote: refs(main, "b"),
			want: refs(main, "b"), wantBase: refs(main, "b"),
		},
		{
			name:  "both moved it to the same commit",
			base:  refs(main, "b"),
			local: refs(main, "c"), remote: refs(main, "c"),
			want: refs(main, "c"), wantBase: refs(main, "c"),
		},
		{
			name:  "both moved it, the peer further: a fast-forward",
			base:  refs(main, "a"),
			local: refs(main, "b"), remote: refs(main, "c"),
			want: refs(main, "c"), wantBase: refs(main, "c"),
		},
		{
			name:  "both moved it, this machine further",
			base:  refs(main, "a"),
			local: refs(main, "c"), remote: refs(main, "b"),
			want: refs(main, "c"), wantBase: refs(main, "b"),
		},
		{
			name:  "no base, as at first sync: the contained commit gives way",
			local: refs(main, "b"), remote: refs(main, "d"),
			want: refs(main, "d"), wantBase: refs(main, "d"),
		},
		{
			name:  "a conflict the peer wins",
			base:  refs(main, "b"),
			local: refs(main, "c"), remote: refs(main, "d"),
			want:      refs(main, "d", ConflictPrefix+"SELF/main", "c"),
			wantBase:  refs(main, "d"),
			conflicts: 1,
		},
		{
			name:  "a conflict this machine wins",
			base:  refs(main, "b"),
			local: refs(main, "d"), remote: refs(main, "c"),
			want:      refs(main, "d", ConflictPrefix+"PEER/main", "c"),
			wantBase:  refs(main, "c"),
			conflicts: 1,
		},
		{
			name:  "the peer deleted it",
			base:  refs(main, "b", "refs/heads/x", "c"),
			local: refs(main, "b", "refs/heads/x", "c"), remote: refs(main, "b"),
			want: refs(main, "b"), wantBase: refs(main, "b"),
		},
		{
			name:  "this machine deleted it",
			base:  refs(main, "b", "refs/heads/x", "c"),
			local: refs(main, "b"), remote: refs(main, "b", "refs/heads/x", "c"),
			want: refs(main, "b"), wantBase: refs(main, "b", "refs/heads/x", "c"),
		},
		{
			name:  "the peer made a new one",
			base:  refs(main, "b"),
			local: refs(main, "b"), remote: refs(main, "b", "refs/tags/v1", "c"),
			want: refs(main, "b", "refs/tags/v1", "c"), wantBase: refs(main, "b", "refs/tags/v1", "c"),
		},
		{
			name:  "an edit beats the peer's delete",
			base:  refs("refs/heads/x", "b"),
			local: refs("refs/heads/x", "c"), remote: refs(),
			want: refs("refs/heads/x", "c"), wantBase: refs(),
		},
		{
			name:  "the peer's edit beats a delete here",
			base:  refs("refs/heads/x", "b"),
			local: refs(), remote: refs("refs/heads/x", "c"),
			want: refs("refs/heads/x", "c"), wantBase: refs("refs/heads/x", "c"),
		},
		{
			name:  "the peer checked out another branch",
			base:  refs("HEAD", "ref: refs/heads/main"),
			local: refs("HEAD", "ref: refs/heads/main"), remote: refs("HEAD", "ref: refs/heads/topic"),
			want: refs("HEAD", "ref: refs/heads/topic"), wantBase: refs("HEAD", "ref: refs/heads/topic"),
		},
		{
			name:  "both checked out another branch: no loser to keep",
			base:  refs("HEAD", "ref: refs/heads/main"),
			local: refs("HEAD", "ref: refs/heads/a"), remote: refs("HEAD", "ref: refs/heads/b"),
			want: refs("HEAD", "ref: refs/heads/b"), wantBase: refs("HEAD", "ref: refs/heads/b"),
		},
		{
			name:  "a branch beats a detached HEAD",
			base:  refs("HEAD", "ref: refs/heads/main"),
			local: refs("HEAD", "ref: refs/heads/a"), remote: refs("HEAD", "c"),
			want: refs("HEAD", "ref: refs/heads/a"), wantBase: refs("HEAD", "c"),
		},
		{
			name:  "a tag of the same commit moved on both sides is not a fast-forward",
			base:  refs(),
			local: refs("refs/tags/v", "1"), remote: refs("refs/tags/v", "2"),
			want:      refs("refs/tags/v", "2", ConflictPrefix+"SELF/tags/v", "1"),
			wantBase:  refs("refs/tags/v", "2"),
			conflicts: 1,
		},
		{
			name:   "a second loser under the same name gets a name of its own",
			base:   refs(main, "a"),
			local:  refs(main, "c", ConflictPrefix+"SELF/main", "9"),
			remote: refs(main, "d", ConflictPrefix+"SELF/main", "9"),
			want: refs(main, "d", ConflictPrefix+"SELF/main", "9",
				ConflictPrefix+"SELF/main-cccccccccccc", "c"),
			wantBase:  refs(main, "d", ConflictPrefix+"SELF/main", "9"),
			conflicts: 1,
		},
		{
			name:      "a loser that is kept already is not kept twice",
			base:      refs(main, "b"),
			local:     refs(main, "d", ConflictPrefix+"THIRD/main", "c"),
			remote:    refs(main, "c"),
			want:      refs(main, "d", ConflictPrefix+"THIRD/main", "c"),
			wantBase:  refs(main, "c"),
			conflicts: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := mergeRefs(t.Context(), h, "SELF", "PEER", tc.base, tc.local, tc.remote)
			if err != nil {
				t.Fatal(err)
			}

			if got := apply(tc.local, p); !maps.Equal(got, tc.want) {
				t.Errorf("refs after the merge:\n got %v\nwant %v", got, tc.want)
			}

			if !maps.Equal(p.base, tc.wantBase) {
				t.Errorf("base after the merge:\n got %v\nwant %v", p.base, tc.wantBase)
			}

			if len(p.conflicts) != tc.conflicts {
				t.Errorf("%d conflicts, want %d: %+v", len(p.conflicts), tc.conflicts, p.conflicts)
			}
		})
	}
}

// Both machines must come to the same refs, whichever of them merges
// first, and a second round must change nothing.
func TestMergeRefsIsSymmetric(t *testing.T) {
	h := fakeHistory{
		parents: map[string][]string{
			oid("a"): nil, oid("b"): {oid("a")}, oid("c"): {oid("b")}, oid("d"): {oid("b")},
			oid("e"): {oid("a")},
		},
		times: map[string]int64{oid("a"): 1, oid("b"): 2, oid("c"): 3, oid("d"): 3, oid("e"): 9},
	}

	values := []string{"", oid("a"), oid("b"), oid("c"), oid("d"), oid("e"), oid("1")}

	const ref = "refs/heads/x"

	set := func(v string) map[string]string {
		if v == "" {
			return refs()
		}

		return refs(ref, v)
	}

	for _, base := range values {
		for _, x := range values {
			for _, y := range values {
				left, right := set(x), set(y)
				leftBase, rightBase := set(base), set(base)

				// Two rounds each way; the second must be quiet.
				for round := range 3 {
					p, err := mergeRefs(t.Context(), h, "L", "R", leftBase, left, right)
					if err != nil {
						t.Fatal(err)
					}

					left, leftBase = apply(left, p), p.base

					q, err := mergeRefs(t.Context(), h, "R", "L", rightBase, right, left)
					if err != nil {
						t.Fatal(err)
					}

					right, rightBase = apply(right, q), q.base

					if round == 2 && len(p.updates)+len(q.updates) != 0 {
						t.Fatalf("base %.1s, %.1s and %.1s: still changing in round 3", base, x, y)
					}
				}

				if !maps.Equal(left, right) {
					t.Fatalf("base %.1s, %.1s and %.1s: left has %v, right has %v",
						base, x, y, left, right)
				}

				// Nothing either side had is lost, unless only the
				// base had it and both, or one, deleted it.
				for _, v := range []string{x, y} {
					if v == "" || v == base {
						continue
					}

					kept := slices.Contains(slices.Collect(maps.Values(left)), v)

					for _, w := range left {
						if ok, _ := h.isAncestor(t.Context(), v, w); ok && h.parents[v] != nil || v == oid("a") {
							kept = true
						}
					}

					if !kept {
						t.Fatalf("base %.1s, %.1s and %.1s: %.1s is not reachable from %v",
							base, x, y, v, left)
					}
				}
			}
		}
	}
}

func TestMergeStash(t *testing.T) {
	entry := func(c string, at int64) stashEntry {
		return stashEntry{oid: oid(c), rest: "T <t@example.com> 0 +0000\tstash " + c, time: at}
	}

	one, two, three := entry("1", 10), entry("2", 20), entry("3", 30)

	list := func(entries []stashEntry) string {
		var b strings.Builder
		for _, e := range entries {
			b.WriteString(e.oid[:1])
		}

		return b.String()
	}

	tests := []struct {
		name          string
		base          []stashEntry
		local, remote []stashEntry
		want          string
		changed       bool
	}{
		{name: "equal", base: []stashEntry{one}, local: []stashEntry{one}, remote: []stashEntry{one}, want: "1"},
		{name: "new on the peer", local: []stashEntry{one}, remote: []stashEntry{two}, want: "12", changed: true},
		{name: "ordered by time", local: []stashEntry{three}, remote: []stashEntry{one, two}, want: "123", changed: true},
		{
			name: "new here only", base: []stashEntry{one},
			local: []stashEntry{one, two}, remote: []stashEntry{one}, want: "12",
		},
		{
			name: "dropped by the peer", base: []stashEntry{one, two},
			local: []stashEntry{one, two}, remote: []stashEntry{two}, want: "2", changed: true,
		},
		{
			name: "dropped here", base: []stashEntry{one, two},
			local: []stashEntry{two}, remote: []stashEntry{one, two}, want: "2",
		},
		{
			name: "dropped by the peer, new here", base: []stashEntry{one},
			local: []stashEntry{one, three}, remote: nil, want: "3", changed: true,
		},
		{
			name: "all dropped by the peer", base: []stashEntry{one},
			local: []stashEntry{one}, remote: nil, want: "", changed: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, changed := mergeStash(stashSet(tc.base), tc.local, tc.remote)
			if list(got) != tc.want || changed != tc.changed {
				t.Errorf("got %q (changed %v), want %q (changed %v)",
					list(got), changed, tc.want, tc.changed)
			}
		})
	}

	// The reflog that is written chains each entry to the one before.
	lines := stashLines([]stashEntry{one, two})
	if !strings.HasPrefix(lines[0], oid("0")+" "+oid("1")+" ") ||
		!strings.HasPrefix(lines[1], oid("1")+" "+oid("2")+" ") {
		t.Errorf("reflog lines: %q", lines)
	}

	back := parseStash(lines)
	if len(back) != 2 || back[1].oid != oid("2") || !strings.HasSuffix(back[1].rest, "\tstash 2") {
		t.Errorf("parsed back: %+v", back)
	}

	reflogLine := "0000000000000000000000000000000000000000 e2acb231b93e42406e974b5a81ea18a0f6fa62f7 " +
		"A U Thor <author@example.com> 1796572595 +0100\tWIP on main: 9699a0c one"

	e, ok := parseStashLine(reflogLine)
	if !ok || e.time != 1796572595 || e.oid != "e2acb231b93e42406e974b5a81ea18a0f6fa62f7" {
		t.Errorf("parsed %+v, %v", e, ok)
	}
}

func TestPeerInputIsValidated(t *testing.T) {
	for name, want := range map[string]bool{
		"HEAD":                         true,
		"refs/heads/main":              true,
		"refs/heads/feature/x-1.2":     true,
		"refs/remotes/origin/HEAD":     true,
		"refs/ladulas-conflict/P/main": true,
		"refs/stash":                   false,
		"refs/bisect/bad":              false,
		"refs/worktree/x":              false,
		"ORIG_HEAD":                    false,
		"main":                         false,
		"refs/heads/a b":               false,
		"refs/heads/a\nupdate HEAD x":  false,
		"refs/heads/a\x00":             false,
		"refs/heads/../../config":      false,
		"refs/heads/x.lock":            false,
		"refs/heads/a:b":               false,
		"refs/heads/a^":                false,
	} {
		if got := validRefName(name); got != want {
			t.Errorf("validRefName(%q) = %v, want %v", name, got, want)
		}
	}

	for value, want := range map[string]bool{
		oid("a"):                true,
		strings.Repeat("a", 64): true,
		"ref: refs/heads/main":  true,
		"ref: HEAD":             false,
		"ref: refs/heads/a\nb":  false,
		"":                      false,
		strings.Repeat("a", 39): false,
		strings.Repeat("A", 40): false,
		oid("a") + "\ndelete x": false,
	} {
		if got := validRefValue(value); got != want {
			t.Errorf("validRefValue(%q) = %v, want %v", value, got, want)
		}
	}

	for key, ok := range map[RepoKey]bool{
		{FolderID: "f", Project: "p", GitDir: ".git"}:           true,
		{FolderID: "f", Project: "p", GitDir: "sub/dir/.git"}:   true,
		{FolderID: "f", Project: "p", GitDir: "sub"}:            false,
		{FolderID: "f", Project: "p", GitDir: ".git/modules/x"}: false,
		{FolderID: "f", Project: "p", GitDir: "../other/.git"}:  false,
		{FolderID: "f", Project: "p", GitDir: "/etc/.git"}:      false,
		{FolderID: "f", Project: "p", GitDir: ".git/x/.git"}:    false,
		{FolderID: "f", Project: "../p", GitDir: ".git"}:        false,
		{FolderID: "f", Project: "p", GitDir: ".GIT"}:           false,
	} {
		if err := checkKey(key); (err == nil) != ok {
			t.Errorf("checkKey(%+v) = %v, want ok %v", key, err, ok)
		}
	}
}

func TestRefRelevantPaths(t *testing.T) {
	for inside, want := range map[string]bool{
		"":                     true,
		"HEAD":                 true,
		"packed-refs":          true,
		"refs/heads/main":      true,
		"refs/tags/v1":         true,
		"logs/refs/stash":      true,
		"index":                false,
		"objects/ab/cdef":      false,
		"objects/pack/x.pack":  false,
		"logs/HEAD":            false,
		"logs/refs/heads/main": false,
		"ORIG_HEAD":            false,
		"FETCH_HEAD":           false,
		"COMMIT_EDITMSG":       false,
		"config":               false,
		"refs/heads/main.lock": false,
		"packed-refs.lock":     false,
	} {
		if got := refRelevant(inside); got != want {
			t.Errorf("refRelevant(%q) = %v, want %v", inside, got, want)
		}
	}

	dir, inside, ok := splitGitPath("a/b/.git/refs/heads/x")
	if !ok || dir != "a/b/.git" || inside != "refs/heads/x" {
		t.Errorf("splitGitPath: %q, %q, %v", dir, inside, ok)
	}

	if _, _, ok := splitGitPath("a/b/git/x"); ok {
		t.Error("splitGitPath found a .git where there is none")
	}
}
