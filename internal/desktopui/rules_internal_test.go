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
	claims   []bool
}

func (r *fakeRules) TakeExecution(claim bool) (told, unreachable []string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.claims = append(r.claims, claim)

	return []string{"agentbox"}, nil, nil
}

func (r *fakeRules) takes() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]bool(nil), r.claims...)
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

// The Rules page takes execution for the agent machines, as `T` does in the
// terminal, and says which machines heard it.
func TestRulesPageTakesExecution(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	rules := &fakeRules{}
	h.rules = rules

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteRules})
	})

	eventually(t, "the take button is drawn", func() bool {
		return read(onUI, func() *widget.Button { return button(u.page, desktop.TakeExecutionLabel) }) != nil
	})

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, desktop.TakeExecutionLabel) }))

	eventually(t, "the daemon's answer is shown", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.page) }),
			"run here now: agentbox")
	})

	if got := rules.takes(); len(got) != 1 || !got[0] {
		t.Errorf("claims %v, want [true]", got)
	}

	// And handed back: the same call, claim false.
	eventually(t, "the buttons are enabled again", func() bool {
		return read(onUI, func() bool {
			return !button(u.page, desktop.ReleaseExecutionLabel).Disabled()
		})
	})

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, desktop.ReleaseExecutionLabel) }))

	eventually(t, "the hand-back is shown", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.page) }),
			"Presence decides again for agentbox")
	})

	if got := rules.takes(); len(got) != 2 || !got[0] || got[1] {
		t.Errorf("claims %v, want [true false]", got)
	}
}
