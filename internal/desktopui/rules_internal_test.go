package desktopui

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/toolrules"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// fakeRules is the tool rules as a front end would hand them over.
type fakeRules struct {
	mu sync.Mutex
	// subject is the waiting request, when a test has one; without it
	// every request is a gh pr view.
	subject  *toolrules.Request
	list     frontend.ToolRules
	saved    []frontend.ToolRule
	deleted  []string
	readOnly []bool
	claims   []bool
	signed   int
}

func (r *fakeRules) SignToolRules() (frontend.ToolRules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.signed++
	r.list.Problems = slices.DeleteFunc(r.list.Problems, func(p frontend.RuleProblem) bool { return p.Rule == "" })

	return r.list, nil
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

	if requestID != "" && r.subject != nil {
		r.proposeFor(&out, nil)

		if candidate != nil {
			var m toolrules.Match

			if err := json.Unmarshal([]byte(candidate.Match), &m); err == nil {
				out.CandidateMatches, _ = m.Matches(*r.subject)
			}
		}

		return out, nil
	}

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

// ProposeToolRule proposes as the daemon does, through toolrules.
func (r *fakeRules) ProposeToolRule(_ string, argvPrefix int) (frontend.ToolRules, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := r.list
	r.proposeFor(&out, []toolrules.ProposeOption{toolrules.WithArgvPrefix(argvPrefix)})

	return out, nil
}

func (r *fakeRules) proposeFor(out *frontend.ToolRules, opts []toolrules.ProposeOption) {
	sub := *r.subject

	out.Subject = &frontend.ToolRuleSubject{
		Kind: string(sub.Kind), Command: sub.Command, Argv: sub.Argv,
		LiteralArgs: toolrules.LiteralArgs(sub.Argv),
	}

	rule := toolrules.ProposeAllow(sub, opts...)

	match, err := json.Marshal(rule.Match)
	if err != nil {
		panic(err)
	}

	out.Proposed = &frontend.ToolRule{ID: rule.ID, Effect: "allow", Match: string(match)}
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
	r.list.Problems = slices.DeleteFunc(r.list.Problems, func(p frontend.RuleProblem) bool { return p.Rule == id })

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

	eventually(t, "the groups are drawn", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.page) }), "1 rule")
	})

	page := read(onUI, func() string { return texts(u.page) })

	for _, want := range []string{desktop.RulesNote, "tools.json", "gh", "Command · 1 rule"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q:\n%s", want, page)
		}
	}

	// The landing page names the command, not the rule.
	if strings.Contains(page, "gh-pr-view") {
		t.Errorf("the landing page lists the rule itself:\n%s", page)
	}

	// The row opens the command's rules, drawn as chips.
	onUI(func() {
		var row *kit.NavRow

		walk(u.page, func(o fyne.CanvasObject) {
			if r, ok := o.(*kit.NavRow); ok && row == nil {
				row = r
			}
		})

		if row == nil {
			t.Fatal("no row to open")
		}

		test.Tap(row)
	})

	if got := read(onUI, func() desktop.Route { return u.route }); got != desktop.RuleGroupRoute("command:gh") {
		t.Fatalf("route %+v after opening the row", got)
	}

	if !read(onUI, func() bool { return u.nav.rules.Selected() }) {
		t.Error("the sidebar no longer highlights Rules on a group's page")
	}

	eventually(t, "the group's rules are drawn", func() bool {
		return read(onUI, func() bool { return button(u.page, "Edit") != nil })
	})

	page = read(onUI, func() string { return texts(u.page) })

	for _, want := range []string{"allow", "gh"} {
		if !strings.Contains(page, want) {
			t.Errorf("the group's page does not say %q:\n%s", want, page)
		}
	}

	// And back.
	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, desktop.BackToRulesLabel) }))

	if got := read(onUI, func() desktop.Route { return u.route }); got != (desktop.Route{Name: desktop.RouteRules}) {
		t.Errorf("route %+v after going back", got)
	}
}

// The argument selector reaches the rule Hugo deleted to test it with: a
// kubectl request whose first argument is a flag starts with nothing
// pinned, and four presses of → pin the context and the subcommands.
func TestRuleSheetArgumentSelector(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	rules := &fakeRules{subject: &toolrules.Request{
		Kind:    toolrules.KindRun,
		Command: "kubectl",
		Argv:    []string{"--context", "gate.tt.se-stage-ele000-0", "get", "hr", "elephant-index"},
	}}
	h.rules = rules

	onUI(func() {
		u.openRuleSheet("req-1", nil)
	})

	matchText := func() string {
		return read(onUI, func() string {
			return sheetEntry(u, true)
		})
	}

	eventually(t, "the selector starts with nothing pinned", func() bool {
		return matchText() == `{"command":"kubectl","argv":["**"]}`
	})

	page := read(onUI, func() string { return texts(u.sheet.body) })
	if !strings.Contains(page, "gate.tt.se-stage-ele000-0") || !strings.Contains(page, desktop.RestChipText) {
		t.Errorf("the selector does not draw the command line:\n%s", page)
	}

	if read(onUI, func() bool { return !button(u.sheet.body, desktop.FewerArgsLabel).Disabled() }) {
		t.Error("Fewer is enabled with nothing pinned")
	}

	// The keys, as somebody with the sheet in front of them presses them.
	for range 3 {
		onUI(func() {
			u.Window.Canvas().OnTypedKey()(&fyne.KeyEvent{Name: fyne.KeyRight})
		})
	}

	// And the button for the last one.
	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.sheet.body, desktop.MoreArgsLabel) }))

	const want = `{"command":"kubectl","argv":["--context","gate.tt.se-stage-ele000-0","get","hr","**"]}`

	eventually(t, "four moves pin the context and get hr", func() bool {
		return matchText() == want
	})

	eventually(t, "the live check says it matches", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.sheet.body) }),
			"Matches this request.")
	})

	if id := read(onUI, func() string { return u.sheet.rule.id.Text }); id != "kubectl-context-gate-tt-se-stage-ele000-0-get-hr" {
		t.Errorf("proposed id %q", id)
	}

	// One fewer, and the rule is about any hr subcommand again.
	onUI(func() {
		u.Window.Canvas().OnTypedKey()(&fyne.KeyEvent{Name: fyne.KeyLeft})
	})

	eventually(t, "← pins one fewer", func() bool {
		return matchText() == `{"command":"kubectl","argv":["--context","gate.tt.se-stage-ele000-0","get","**"]}`
	})
}

// sheetEntry is the text of the rule sheet's match field, or with multi
// false of its name field, the first one-line field on it.
func sheetEntry(u *UI, multi bool) string {
	if u.sheet == nil {
		return ""
	}

	found := ""
	done := false

	walk(u.sheet.body, func(o fyne.CanvasObject) {
		if e, ok := o.(*widget.Entry); ok && !done && e.MultiLine == multi {
			found, done = e.Text, true
		}
	})

	return found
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

	tap(t, u, onUI, read(onUI, func() *kit.Button { return u.sheet.rule.save }))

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

// Rows the daemon does not believe are listed over the rules, each with its
// remedy, and Rules is marked in the sidebar until they are gone.
func TestRulesPageShowsWhatIsNotBelieved(t *testing.T) {
	u, h, onUI := newUI(t, bridge.Options{})

	rules := &fakeRules{list: frontend.ToolRules{
		Path:   "/home/hugo/.local/share/ladulas/rules.db",
		Loaded: true,
		Problems: []frontend.RuleProblem{
			{Rule: "old", Text: "rule old is not one of the rules in force"},
			{Text: "rule no-push was removed outside ladulasd"},
		},
	}}
	h.rules = rules

	var asked []string

	onUI(func() {
		u.Confirm = func(title, _, _ string, yes func()) {
			asked = append(asked, title)
			yes()
		}
	})

	poll(u)

	onUI(func() {
		u.navigate(desktop.Route{Name: desktop.RouteRules})
	})

	eventually(t, "the problems are drawn", func() bool {
		return strings.Contains(read(onUI, func() string { return texts(u.page) }), desktop.RuleProblemsHeading)
	})

	page := read(onUI, func() string { return texts(u.page) })
	for _, want := range []string{"Rule old is not one of the rules in force", "Rule no-push was removed"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q:\n%s", want, page)
		}
	}

	if got := read(onUI, func() string { return u.nav.rules.Badge() }); got != desktop.RuleProblemsMark {
		t.Errorf("the sidebar marks Rules %q", got)
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, desktop.RemoveRowLabel) }))

	eventually(t, "the row is removed", func() bool {
		rules.mu.Lock()
		defer rules.mu.Unlock()

		return slices.Equal(rules.deleted, []string{"old"})
	})

	eventually(t, "the page is drawn again without it", func() bool {
		return read(onUI, func() bool {
			return !strings.Contains(texts(u.page), "Rule old") && button(u.page, desktop.SignRulesLabel) != nil
		})
	})

	tap(t, u, onUI, read(onUI, func() *widget.Button { return button(u.page, desktop.SignRulesLabel) }))

	eventually(t, "the banner and the mark go", func() bool {
		return read(onUI, func() bool {
			return !strings.Contains(texts(u.page), desktop.RuleProblemsHeading) && u.nav.rules.Badge() == ""
		})
	})

	if len(asked) != 2 {
		t.Errorf("asked %v before acting", asked)
	}
}
