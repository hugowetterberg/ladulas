package tui

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/toolrules"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// ruleDaemon is the tool rules as the daemon keeps them, with the matching
// done by the same matcher ladulasd uses, so that the live check in these
// tests is the check the editor would get.
type ruleDaemon struct {
	rules    []toolrules.Rule
	readOnly bool
	request  toolrules.Request
	waiting  bool
	saves    int
	deletes  []string
	problems []frontend.RuleProblem
}

func (d *ruleDaemon) ToolRules(id string, candidate *frontend.ToolRule) (frontend.ToolRules, error) {
	out := d.list()

	if id == "" {
		return out, nil
	}

	if !d.waiting {
		return frontend.ToolRules{}, errors.New("read the tool rules: that request is no longer waiting")
	}

	for _, r := range d.rules {
		if ok, _ := r.Match.Matches(d.request); ok {
			out.Matched = append(out.Matched, r.ID)
		}
	}

	proposed, _ := wireOfRule(toolrules.ProposeAllow(d.request,
		toolrules.WithProposedID(toolrules.ProposeID(d.request))))
	out.Proposed = &proposed

	if candidate != nil {
		r, err := ruleOfWire(*candidate)
		if err != nil {
			return frontend.ToolRules{}, err
		}

		out.CandidateMatches, _ = r.Match.Matches(d.request)
	}

	return out, nil
}

func (d *ruleDaemon) list() frontend.ToolRules {
	out := frontend.ToolRules{ReadOnlyAutoApprove: d.readOnly, Path: "/tmp/tools.json", Problems: d.problems}

	for _, r := range d.rules {
		wire, _ := wireOfRule(r)
		out.Rules = append(out.Rules, wire)
	}

	return out
}

func (d *ruleDaemon) SaveToolRule(wire frontend.ToolRule) (frontend.ToolRules, error) {
	r, err := ruleOfWire(wire)
	if err != nil {
		return frontend.ToolRules{}, err
	}

	d.saves++

	if i := slices.IndexFunc(d.rules, func(have toolrules.Rule) bool { return have.ID == r.ID }); i >= 0 {
		d.rules[i] = r
	} else {
		d.rules = append(d.rules, r)
	}

	return d.list(), nil
}

func (d *ruleDaemon) DeleteToolRule(id string) (frontend.ToolRules, error) {
	d.deletes = append(d.deletes, id)
	d.rules = slices.DeleteFunc(d.rules, func(r toolrules.Rule) bool { return r.ID == id })

	return d.list(), nil
}

func (d *ruleDaemon) SetReadOnlyAutoApprove(enabled bool) (frontend.ToolRules, error) {
	d.readOnly = enabled

	return d.list(), nil
}

func (d *ruleDaemon) rule(id string) (toolrules.Rule, bool) {
	for _, r := range d.rules {
		if r.ID == id {
			return r, true
		}
	}

	return toolrules.Rule{}, false
}

// ghRequest is a tool request on the card: `gh pr view 12`, run from guppy.
func ghRequest(t *testing.T) (*model, *stub, *ruleDaemon) {
	t.Helper()

	host := &stub{view: bridge.RequestView{
		ID: "req-1", Kind: "tool-use", Title: "Run gh", Subject: "pr view 12",
	}}
	m := newModel(frontend.NewAPI(host.handler()), "/run/user/1000/ladulas/control.sock")

	daemon := &ruleDaemon{
		waiting: true,
		request: toolrules.Request{
			Kind: toolrules.KindRun, Command: "gh", Argv: []string{"pr", "view", "12"},
		},
		rules: []toolrules.Rule{
			{ID: "kubectl-get", Effect: toolrules.EffectAllow,
				Match: toolrules.Match{Command: "kubectl", Argv: []string{"get", "**"}}},
			{ID: "gh-anything", Effect: toolrules.EffectDeny, Reason: "no",
				Match: toolrules.Match{Command: "gh"}},
		},
	}

	m.rules = daemon
	m.width, m.height, m.attached = 120, 50, true

	m.present(presentMsg{id: "req-1", since: time.Now(), view: host.view})

	return m, host, daemon
}

// typeText types a string one key at a time, the way somebody does.
func typeText(t *testing.T, m *model, text string) {
	t.Helper()

	for _, r := range text {
		press(t, m, string(r))
	}
}

// The editor opens over the request on the card, lists the rules and says
// which of them reach it.
func TestTheRuleEditorMarksTheRulesThatMatchTheRequest(t *testing.T) {
	m, host, _ := ghRequest(t)

	press(t, m, "e")

	if m.mode != modeRules {
		t.Fatalf("e did not open the rule editor, mode %d", m.mode)
	}

	screen := m.render()

	for _, want := range []string{"Tool rules: 2", "kubectl-get", "gh-anything", "Run gh"} {
		if !strings.Contains(screen, want) {
			t.Errorf("the editor does not say %q:\n%s", want, screen)
		}
	}

	var marked []string

	for _, line := range strings.Split(screen, "\n") {
		if strings.Contains(line, "matches this request") {
			marked = append(marked, line)
		}
	}

	if len(marked) != 1 || !strings.Contains(marked[0], "gh-anything") {
		t.Errorf("the matching rules are marked on %q", marked)
	}

	// d in the editor is about a rule, never the request under it.
	press(t, m, "d")

	if len(host.sent()) != 0 {
		t.Fatal("d in the rule editor answered the request")
	}

	if m.editor.confirm == nil {
		t.Fatal("d did not ask before deleting")
	}

	press(t, m, "n")

	if m.editor.confirm != nil || m.editor.form != nil {
		t.Fatal("a key other than y did not just close the question")
	}

	press(t, m, "esc")

	if m.mode != modeCard || m.editor != nil {
		t.Fatal("esc did not hand the screen back to the card")
	}
}

// A new rule over a request starts from the proposal, the live check says
// whether it reaches the request as it is being narrowed, and ctrl+s saves it
// through the daemon.
func TestARuleIsWrittenAgainstTheRequestAndSaved(t *testing.T) {
	m, host, daemon := ghRequest(t)

	press(t, m, "e", "n")

	f := m.editor.form
	if f == nil || !f.creating {
		t.Fatal("n did not open a new rule")
	}

	if f.command != "gh" {
		t.Fatalf("the new rule did not start from the proposal: %+v", f)
	}

	if !strings.Contains(m.render(), "matches Run gh") {
		t.Fatalf("the live check does not say the proposal matches:\n%s", m.render())
	}

	// Change the command to something else: the check follows.
	f.cursor = rowIndex(t, f, fieldCommand, -1)
	press(t, m, "enter", "ctrl+u")
	typeText(t, m, "glab")
	press(t, m, "enter")

	if f.command != "glab" {
		t.Fatalf("typing did not change the command: %q", f.command)
	}

	if !strings.Contains(m.render(), "does not match Run gh") {
		t.Fatalf("the live check did not follow the change:\n%s", m.render())
	}

	press(t, m, "ctrl+s")

	if m.editor.form != nil {
		t.Fatalf("the form did not close on save: %q", m.editor.form.err)
	}

	saved, ok := daemon.rule(f.id)
	if !ok || saved.Match.Command != "glab" || saved.Effect != toolrules.EffectAllow {
		t.Fatalf("the daemon holds %+v", daemon.rules)
	}

	if len(host.sent()) != 0 {
		t.Fatal("saving a rule in the editor answered the request")
	}

	if !strings.Contains(m.render(), "Tool rules: 3") {
		t.Errorf("the list was not re-read after the save:\n%s", m.render())
	}
}

// A rule that does not parse is never sent: the form says why and stays open.
func TestAnUnfinishedRuleIsNotSaved(t *testing.T) {
	m, _, daemon := ghRequest(t)

	press(t, m, "e", "n")

	f := m.editor.form

	// An argv element added and left empty.
	f.cursor = rowIndex(t, f, fieldArgv, -1)
	press(t, m, "enter", "enter")

	press(t, m, "ctrl+s")

	if daemon.saves != 0 {
		t.Fatal("a rule with an empty argv element was saved")
	}

	if m.editor.form == nil || !strings.Contains(m.editor.form.err, "empty") {
		t.Fatalf("the form does not say what is wrong: %+v", m.editor.form)
	}
}

// Renaming a rule takes the old id away, so the rule is not doubled.
func TestARenamedRuleReplacesTheOldOne(t *testing.T) {
	m, _, daemon := ghRequest(t)

	press(t, m, "e", "enter")

	f := m.editor.form
	if f == nil || f.original.ID != "kubectl-get" {
		t.Fatal("enter did not open the selected rule")
	}

	f.cursor = rowIndex(t, f, fieldRuleID, -1)
	press(t, m, "enter", "ctrl+u")
	typeText(t, m, "kubectl-read")
	press(t, m, "enter", "ctrl+s")

	if _, ok := daemon.rule("kubectl-get"); ok {
		t.Error("the old id is still there")
	}

	if _, ok := daemon.rule("kubectl-read"); !ok {
		t.Error("the renamed rule was not saved")
	}
}

// y deletes; the list follows.
func TestDeletingARuleAsksFirst(t *testing.T) {
	m, _, daemon := ghRequest(t)

	press(t, m, "e", "d", "y")

	if len(daemon.deletes) != 1 || daemon.deletes[0] != "kubectl-get" {
		t.Fatalf("deleted %q", daemon.deletes)
	}

	if !strings.Contains(m.render(), "Tool rules: 1") {
		t.Errorf("the list was not re-read:\n%s", m.render())
	}
}

// o turns read-only auto-approval the other way, and the title says so.
func TestReadOnlyAutoApprovalIsToggledFromTheList(t *testing.T) {
	m, _, daemon := ghRequest(t)

	press(t, m, "e", "o")

	if !daemon.readOnly || !strings.Contains(ansi.Strip(m.render()), "read-only auto-approval on") {
		t.Fatalf("o did not turn it on:\n%s", m.render())
	}
}

// A request settled elsewhere while the editor is open does not take the
// editor away: somebody in the middle of a rule keeps writing it.
func TestASettledRequestLeavesTheEditorOpen(t *testing.T) {
	m, _, daemon := ghRequest(t)

	press(t, m, "e", "n")

	daemon.waiting = false
	m.dismiss("req-1")

	if m.mode != modeRules || m.editor.form == nil {
		t.Fatal("the editor was closed under somebody writing a rule")
	}

	if m.editor.request != "" {
		t.Error("the editor still checks against a request that is gone")
	}

	if strings.Contains(m.render(), "this request") {
		t.Errorf("the form still checks against the request:\n%s", m.render())
	}
}

// With nothing on the card the editor still opens, on the rules alone, and a
// new rule is empty.
func TestTheEditorOpensWithNoRequest(t *testing.T) {
	m, _, _ := ghRequest(t)
	m.dismiss("req-1")

	press(t, m, "e", "n")

	f := m.editor.form
	if f == nil || f.command != "" || f.id != "rule" {
		t.Fatalf("the new rule is not empty: %+v", f)
	}
}

// The form parses into exactly the rule the file would hold.
func TestTheFormParsesIntoARule(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

	f := newRuleForm(toolrules.Rule{
		ID: "gh-read", Effect: toolrules.EffectAllow,
		Match: toolrules.Match{
			Command: "gh", Argv: []string{"api", "**"}, ArgvExcludes: []string{"-X"},
			Where: map[string]toolrules.Values{"arguments.op": {"get", "list"}},
		},
	}, false)

	f.expires = "2h"

	r, err := f.rule(now)
	if err != nil {
		t.Fatal(err)
	}

	if r.Expires == nil || !r.Expires.Equal(now.Add(2*time.Hour)) {
		t.Errorf("expires %v", r.Expires)
	}

	got, _ := json.Marshal(r.Match)
	want := `{"command":"gh","argv":["api","**"],"argv_excludes":["-X"],"where":{"arguments.op":["get","list"]}}`

	if string(got) != want {
		t.Errorf("match\n got %s\nwant %s", got, want)
	}

	f.where = append(f.where, whereCondition{path: "arguments.op", values: []string{"x"}})

	if _, err := f.rule(now); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Errorf("two conditions on one path: %v", err)
	}

	if _, err := parseExpiry("-5m", now); err == nil {
		t.Error("an expiry in the past was accepted")
	}

	if _, err := parseExpiry("tomorrow", now); err == nil {
		t.Error("nonsense was accepted as an expiry")
	}
}

func rowIndex(t *testing.T, f *ruleForm, id field, entry int) int {
	t.Helper()

	for i, row := range f.rows {
		if row.field == id && (row.kind == rowList || row.kind == rowText ||
			row.kind == rowChoice) && entry < 0 {
			return i
		}
	}

	t.Fatalf("no row for field %d", id)

	return -1
}

type fakeTaker struct{ claims []bool }

func (f *fakeTaker) TakeExecution(claim bool) ([]string, []string, error) {
	f.claims = append(f.claims, claim)

	return []string{"guppy"}, []string{"minnow"}, nil
}

// T is docat's take-over: it claims execution and says who heard it.
func TestTTakesExecution(t *testing.T) {
	m, host, _ := ghRequest(t)
	taker := &fakeTaker{}
	m.taker = taker

	press(t, m, "T")

	if len(taker.claims) != 1 || !taker.claims[0] {
		t.Fatalf("claims %v", taker.claims)
	}

	if !strings.Contains(m.status, "guppy") || !strings.Contains(m.status, "minnow") {
		t.Errorf("the status does not say who heard it: %q", m.status)
	}

	if len(host.sent()) != 0 {
		t.Error("T answered the request")
	}
}

// The rows the daemon does not believe are listed over the rules, with the
// command that clears each one.
func TestTheEditorSaysWhatIsNotBelieved(t *testing.T) {
	m, _, daemon := ghRequest(t)

	daemon.problems = []frontend.RuleProblem{
		{Rule: "old", Text: "rule old is not one of the rules in force"},
		{Text: "rule no-push was removed outside ladulasd"},
	}

	press(t, m, "e")

	screen := m.render()

	for _, want := range []string{
		"no rule allows anything", "ladulas rules rm old", "rule no-push was removed",
		"clear at the next change", "kubectl-get",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("the editor does not say %q:\n%s", want, screen)
		}
	}
}
