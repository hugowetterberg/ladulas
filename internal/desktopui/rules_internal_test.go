package desktopui

import (
	"strings"
	"sync"
	"testing"

	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// fakeRules is the tool rules as a front end would hand them over.
type fakeRules struct {
	mu       sync.Mutex
	list     frontend.ToolRules
	saved    []frontend.ToolRule
	deleted  []string
	readOnly []bool
}

func (r *fakeRules) ToolRules(requestID string, candidate *frontend.ToolRule) (frontend.ToolRules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := r.list

	if requestID != "" {
		out.Proposed = &frontend.ToolRule{
			ID: "gh-pr-view", Effect: "allow", Match: `{"command":"gh","argv":["pr","view","*"]}`,
		}

		if candidate != nil {
			out.CandidateMatches = strings.Contains(candidate.Match, `"gh"`)
		}
	}

	return out, nil
}

func (r *fakeRules) SaveToolRule(rule frontend.ToolRule) (frontend.ToolRules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.saved = append(r.saved, rule)
	r.list.Rules = append(r.list.Rules, rule)

	return r.list, nil
}

func (r *fakeRules) DeleteToolRule(id string) (frontend.ToolRules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.deleted = append(r.deleted, id)

	return r.list, nil
}

func (r *fakeRules) SetReadOnlyAutoApprove(enabled bool) (frontend.ToolRules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.readOnly = append(r.readOnly, enabled)
	r.list.ReadOnlyAutoApprove = enabled

	return r.list, nil
}

func (r *fakeRules) savedRules() []frontend.ToolRule {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]frontend.ToolRule(nil), r.saved...)
}

func TestRulesPageListsTheRules(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	rules := &fakeRules{list: frontend.ToolRules{
		Path: "/home/hugo/.config/ladulas/tools.json",
		Rules: []frontend.ToolRule{{
			ID: "gh-pr-view", Effect: "allow", Match: `{"command":"gh"}`,
		}},
	}}
	h.rules = rules

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteRules})
	})

	eventually(t, "the rules are drawn", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.page) }), "gh-pr-view")
	})

	page := read(onUI, func() string { return texts(u.page) })

	for _, want := range []string{desktop.RulesNote, "tools.json"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q:\n%s", want, page)
		}
	}
}

// A rule written from a request starts from the rule proposed for it, is
// checked against it, and is saved through the front end.
func TestRuleSheetFromARequest(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	rules := &fakeRules{}
	h.rules = rules

	onUI(func() {
		u.openRuleSheet("req-1", nil)
	})

	eventually(t, "the proposal fills the sheet", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.sheet.body) }),
			"Matches this request.")
	})

	save := read(onUI, func() any { return button(u.sheet.body, "Save the rule") })
	if save == nil {
		t.Fatal("no save button")
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.sheet.body, "Save the rule") }))

	eventually(t, "the rule is saved", func() bool {
		return len(rules.savedRules()) == 1
	})

	if got := rules.savedRules()[0]; got.ID != "gh-pr-view" || got.Effect != "allow" {
		t.Errorf("saved %+v", got)
	}
}
