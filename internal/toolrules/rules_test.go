package toolrules

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestValuesUnmarshal(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
		bad  bool
	}{
		{name: "single", in: `"list"`, want: []string{"list"}},
		{name: "list", in: `["list","get"]`, want: []string{"list", "get"}},
		{name: "number", in: `3`, bad: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var v Values

			err := json.Unmarshal([]byte(c.in), &v)

			switch {
			case c.bad && err == nil:
				t.Fatalf("want an error, got %v", v)
			case c.bad:
				return
			case err != nil:
				t.Fatalf("unmarshal: %v", err)
			}

			if len(v) != len(c.want) {
				t.Fatalf("got %v, want %v", v, c.want)
			}

			for i := range v {
				if v[i] != c.want[i] {
					t.Errorf("value %d: got %q, want %q", i, v[i], c.want[i])
				}
			}
		})
	}
}

func TestMatchName(t *testing.T) {
	cases := []struct {
		pattern string
		name    string
		want    bool
	}{
		{pattern: "", name: "anything", want: true},
		{pattern: "gh", name: "gh", want: true},
		{pattern: "gh", name: "kubectl", want: false},
		{pattern: "grafana*", name: "grafana-old", want: true},
		{pattern: "*", name: "alerting_manage_rules", want: true},
	}

	for _, c := range cases {
		t.Run(c.pattern+"/"+c.name, func(t *testing.T) {
			got, err := MatchName(c.pattern, c.name)
			if err != nil {
				t.Fatalf("match: %v", err)
			}

			if got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestLoadStampsSourceAndOrigin(t *testing.T) {
	const file = `{"rules":[
		{"id":"gh-pr-view","match":{"command":"gh","argv":["pr","view","**"]},"class":"read-only"},
		{"id":"gh-no-delete","match":{"command":"gh","argv":["repo","delete","**"]},"effect":"deny","reason":"never from Claude"}
	]}`

	loaded, err := Load(strings.NewReader(file), SourceOperator, "rules.json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	if len(loaded) != 2 {
		t.Fatalf("got %d rules, want 2", len(loaded))
	}

	for _, r := range loaded {
		if r.Source != SourceOperator {
			t.Errorf("rule %s: got source %q", r.ID, r.Source)
		}

		if r.Origin != "rules.json" {
			t.Errorf("rule %s: got origin %q", r.ID, r.Origin)
		}
	}
}

func TestLoadRejectsUnusableRules(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{name: "no id", in: `{"rules":[{"match":{"command":"gh"},"class":"read-only"}]}`},
		{name: "no class or effect", in: `{"rules":[{"id":"x","match":{"command":"gh"}}]}`},
		{name: "both", in: `{"rules":[{"id":"x","match":{"command":"gh"},"class":"read-only","effect":"allow"}]}`},
		{name: "empty match", in: `{"rules":[{"id":"x","match":{},"class":"read-only"}]}`},
		{name: "rest not last", in: `{"rules":[{"id":"x","match":{"command":"gh","argv":["**","view"]},"class":"read-only"}]}`},
		{name: "unknown effect", in: `{"rules":[{"id":"x","match":{"command":"gh"},"effect":"maybe"}]}`},
		{
			name: "unknown kind",
			in:   `{"rules":[{"id":"x","match":{"kind":"resolve","command":"gh"},"class":"read-only"}]}`,
		},
		{
			// A kind narrows what the rest of the match reaches; on
			// its own it says nothing about what the request does,
			// so an allow rule of that shape would hand over every
			// resolution there is.
			name: "a kind on its own is not a condition",
			in:   `{"rules":[{"id":"x","match":{"kind":"secrets"},"effect":"allow"}]}`,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Load(strings.NewReader(c.in), SourceOperator, "rules.json"); err == nil {
				t.Fatal("want an error, got none")
			}
		})
	}
}

func TestRulesetLayerReplacesByID(t *testing.T) {
	shipped := []Rule{
		{ID: "a", Match: Match{Command: "gh"}, Class: ClassReadOnly, Source: SourceShipped},
		{ID: "b", Match: Match{Command: "kubectl"}, Class: ClassReadOnly, Source: SourceShipped},
	}

	s := NewRuleset(shipped...)

	s.Layer([]Rule{
		{ID: "b", Match: Match{Command: "kubectl"}, Effect: EffectDeny, Source: SourceOperator},
		{ID: "c", Match: Match{Command: "docker"}, Effect: EffectDeny, Source: SourceOperator},
	})

	got := s.Rules()

	if len(got) != 3 {
		t.Fatalf("got %d rules, want 3", len(got))
	}

	if got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "c" {
		t.Fatalf("got order %s %s %s, want a b c", got[0].ID, got[1].ID, got[2].ID)
	}

	if got[1].Source != SourceOperator || got[1].Effect != EffectDeny {
		t.Errorf("rule b: want the operator's replacement, got %+v", got[1])
	}
}

func TestRulesetPruneDropsExpired(t *testing.T) {
	now := time.Date(2026, 9, 8, 17, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	s := NewRuleset(
		Rule{ID: "gone", Match: Match{Command: "gh"}, Effect: EffectAllow, Expires: &past},
		Rule{ID: "live", Match: Match{Command: "gh"}, Effect: EffectAllow, Expires: &future},
		Rule{ID: "forever", Match: Match{Command: "gh"}, Class: ClassReadOnly},
	)

	dropped := s.Prune(now)

	if len(dropped) != 1 || dropped[0].ID != "gone" {
		t.Fatalf("got dropped %+v, want just gone", dropped)
	}

	kept := s.Rules()

	if len(kept) != 2 || kept[0].ID != "live" || kept[1].ID != "forever" {
		t.Fatalf("got kept %+v, want live and forever", kept)
	}
}

func TestSaveOmitsLoaderFields(t *testing.T) {
	var b strings.Builder

	err := Save(&b, []Rule{{
		ID:     "a",
		Match:  Match{Command: "gh"},
		Class:  ClassReadOnly,
		Source: SourceShipped,
		Origin: "gh.json",
	}})
	if err != nil {
		t.Fatalf("save: %v", err)
	}

	if strings.Contains(b.String(), "gh.json") || strings.Contains(b.String(), "shipped") {
		t.Errorf("saved rules carry loader fields:\n%s", b.String())
	}
}
