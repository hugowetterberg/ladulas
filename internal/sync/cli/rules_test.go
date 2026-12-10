package cli_test

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func TestRulesCommands(t *testing.T) {
	a := daemontest.Start(t, "a")

	r := run(t, a, nil, "rules", "add", "*.log")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "Added ignore rule ") {
		t.Fatalf("add: %+v", r)
	}

	id := addedID(t, r.stdout)

	r = run(t, a, nil, "rules", "approve", "--folder", "f", "--project", "p", "data/*.parquet")
	if r.code != 0 {
		t.Fatalf("approve: %+v", r)
	}

	r = run(t, a, nil, "rules", "approve", "data/*.parquet")
	if r.code == 0 {
		t.Error("approval without a project accepted")
	}

	r = run(t, a, nil, "rules", "add", "--folder", "f", "--project", "p", "build/")
	if r.code != 0 {
		t.Fatalf("add a project rule: %+v", r)
	}

	pid := addedID(t, r.stdout)

	r = run(t, a, nil, "rules", "promote", pid, "--to", "folder")
	if r.code != 0 || !strings.Contains(r.stdout, "to the parent tier") {
		t.Fatalf("promote to the folder: %+v", r)
	}

	r = run(t, a, nil, "rules", "promote", pid, "--to", "folder")
	if r.code == 0 {
		t.Error("promoted a folder rule to the folder tier")
	}

	r = run(t, a, nil, "rules", "promote", pid, "--to", "project")
	if r.code == 0 {
		t.Error("promoted a rule to the project tier")
	}

	r = run(t, a, nil, "rules", "promote", pid, "--to", "global")
	if r.code != 0 || !strings.Contains(r.stdout, "to the global tier") {
		t.Fatalf("promote to global: %+v", r)
	}

	r = run(t, a, nil, "rules", "list", "--kind", "ignore")
	if r.code != 0 || !regexp.MustCompile(`(?m)^`+pid+`\s+ignore\s+global\s+-\s+-\s+build/`).MatchString(r.stdout) {
		t.Fatalf("list after promotion: %+v", r)
	}

	r = run(t, a, nil, "rules", "list")
	if r.code != 0 || !strings.Contains(r.stdout, "*.log") ||
		!strings.Contains(r.stdout, "data/*.parquet") {
		t.Fatalf("list: %+v", r)
	}

	r = run(t, a, nil, "rules", "list", "--kind", "approve")
	if r.code != 0 || strings.Contains(r.stdout, "*.log") {
		t.Fatalf("list approvals: %+v", r)
	}

	r = run(t, a, nil, "rules", "edit", id, "*.tmp")
	if r.code != 0 || !strings.Contains(r.stdout, "*.tmp") {
		t.Fatalf("edit: %+v", r)
	}

	r = run(t, a, nil, "rules", "rm", id)
	if r.code != 0 {
		t.Fatalf("rm: %+v", r)
	}

	r = run(t, a, nil, "rules", "history")
	if r.code != 0 {
		t.Fatalf("history: %+v", r)
	}

	// The newest change is the deletion; undo it.
	m := regexp.MustCompile(`(?m)^(\d+)\s.*\sdelete\s+cli\s`).FindStringSubmatch(r.stdout)
	if m == nil {
		t.Fatalf("no deletion in the history:\n%s", r.stdout)
	}

	r = run(t, a, nil, "rules", "undo", m[1])
	if r.code != 0 || !strings.HasPrefix(r.stdout, "Undid change "+m[1]) {
		t.Fatalf("undo: %+v", r)
	}

	r = run(t, a, nil, "rules", "list", "--kind", "ignore")
	if r.code != 0 || !strings.Contains(r.stdout, "*.tmp") {
		t.Fatalf("list after undo: %+v", r)
	}

	r = run(t, a, nil, "rules", "undo", m[1])
	if r.code == 0 {
		t.Error("undid a change twice")
	}

	r = run(t, a, nil, "rules", "pending")
	if r.code != 0 || !strings.Contains(r.stdout, "No large files are waiting (limit 100.0 MiB)") {
		t.Fatalf("pending: %+v", r)
	}
}

var addedRule = regexp.MustCompile(`Added \w+ rule ([0-9a-f]+)`)

func addedID(t *testing.T, stdout string) string {
	t.Helper()

	m := addedRule.FindStringSubmatch(stdout)
	if m == nil {
		t.Fatalf("no rule ID in %q", stdout)
	}

	return m[1]
}

// TestRulesCommandIsAPersonOnATrustedMachine: the CLI is a person on a
// trusted machine and the agent on an agent machine (decision BM), and the
// list says whose each rule is.
func TestRulesCommandIsAPersonOnATrustedMachine(t *testing.T) {
	ws := daemontest.Start(t, "workstation")
	box := daemontest.Start(t, "box")

	daemontest.PairAgent(t, ws, box)

	r := run(t, ws, nil, "rules", "add", "secrets/")
	if r.code != 0 || !strings.Contains(r.stdout, "a person's") {
		t.Fatalf("add on the trusted machine: %+v", r)
	}

	id := addedID(t, r.stdout)

	r = run(t, ws, nil, "rules", "list")
	if r.code != 0 || !regexp.MustCompile(`(?m)^`+id+`\s+ignore\s+global\s+-\s+-\s+secrets/\s+person\s`).MatchString(r.stdout) {
		t.Fatalf("list: %+v", r)
	}

	r = run(t, box, nil, "rules", "add", "*.tmp")
	if r.code != 0 || !strings.Contains(r.stdout, "the agent's") {
		t.Fatalf("add on the agent machine: %+v", r)
	}

	// The agent machine has the person's rule, and its CLI cannot
	// change it, nor protect its own.
	waitForRule(t, box, id)

	r = run(t, box, nil, "rules", "rm", id)
	if r.code == 0 || !strings.Contains(r.stderr, "a person's") {
		t.Fatalf("rm on the agent machine: %+v", r)
	}

	r = run(t, box, nil, "rules", "protect", addedID(t, run(t, box, nil, "rules", "add", "x/").stdout))
	if r.code == 0 {
		t.Fatalf("protect on the agent machine without an approval: %+v", r)
	}

	// On the trusted machine the CLI may change a person's rule.
	r = run(t, ws, nil, "rules", "edit", id, "secret/")
	if r.code != 0 {
		t.Fatalf("edit on the trusted machine: %+v", r)
	}
}

func waitForRule(t *testing.T, inst *daemontest.Instance, id string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for time.Now().Before(deadline) {
		_, err := inst.Daemon.Rules().ResolveID(t.Context(), id)
		if err == nil {
			return
		}

		time.Sleep(50 * time.Millisecond)
	}

	t.Fatalf("rule %s never reached %s", id, inst.Name)
}

// protectDecider answers protections as a person on the trusted machine
// would, and remembers what the card showed.
type protectDecider struct {
	approve bool
	// during runs while the card is up, before the answer.
	during func(req *ladulasv1.RuleProtectRequest)

	mu    sync.Mutex
	asked []*ladulasv1.RuleProtectRequest
}

func (d *protectDecider) DecideRuleProtect(
	_ context.Context, req *ladulasv1.RuleProtectRequest,
) (*ladulasv1.DecideRuleProtectResponse, error) {
	d.mu.Lock()
	during := d.during
	d.mu.Unlock()

	if during != nil {
		during(req)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	d.asked = append(d.asked, req)

	if !d.approve {
		return &ladulasv1.DecideRuleProtectResponse{
			Decision: ladulasv1.Decision_DECISION_DENY,
			Source:   ladulasv1.DecisionSource_DECISION_SOURCE_USER,
			Reason:   "not this one",
		}, nil
	}

	return &ladulasv1.DecideRuleProtectResponse{
		Decision: ladulasv1.Decision_DECISION_APPROVE,
		Source:   ladulasv1.DecisionSource_DECISION_SOURCE_USER,
	}, nil
}

// TestProtectFromAnAgentMachineAsksATrustedOne: on an agent machine,
// --protect asks a trusted machine, where a person approves, and the rule
// comes back a person's on both (decision BM).
func TestProtectFromAnAgentMachineAsksATrustedOne(t *testing.T) {
	decider := &protectDecider{approve: true}

	ws := daemontest.Start(t, "workstation", daemontest.WithProtect(decider))
	box := daemontest.Start(t, "box")

	daemontest.PairAgent(t, ws, box)

	r := run(t, box, nil, "rules", "add", "--protect", ".env")
	if r.code != 0 || !strings.Contains(r.stdout, "the agent's") || !strings.Contains(r.stdout, "is a person's") {
		t.Fatalf("add --protect on the agent machine: %+v", r)
	}

	id := addedID(t, r.stdout)

	decider.mu.Lock()
	asked := decider.asked
	decider.mu.Unlock()

	if len(asked) != 1 || asked[0].GetPattern() != ".env" || asked[0].GetMachineFingerprint() != box.ID() {
		t.Fatalf("the card: %+v", asked)
	}

	for _, inst := range []*daemontest.Instance{ws, box} {
		full, err := inst.Daemon.Rules().ResolveID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}

		got, err := inst.Daemon.Rules().Get(t.Context(), full)
		if err != nil || got.Owner != rules.OwnerPerson {
			t.Fatalf("on %s: %+v, %v", inst.Name, got, err)
		}
	}

	// Now the agent machine's CLI cannot remove it.
	r = run(t, box, nil, "rules", "rm", id)
	if r.code == 0 {
		t.Fatalf("rm of the protected rule: %+v", r)
	}

	// A person who says no leaves it the agent's.
	decider.mu.Lock()
	decider.approve = false
	decider.mu.Unlock()

	r = run(t, box, nil, "rules", "protect", addedID(t, run(t, box, nil, "rules", "add", "*.key").stdout))
	if r.code == 0 || !strings.Contains(r.stderr, "not this one") {
		t.Fatalf("a declined protection: %+v", r)
	}
}

// TestProtectWithNoTrustedMachine: an agent machine with nobody to ask is
// told to use the app on a trusted machine.
func TestProtectWithNoTrustedMachine(t *testing.T) {
	box := daemontest.Start(t, "lonely")

	r := run(t, box, nil, "rules", "add", "--protect", ".env")
	if r.code == 0 || !strings.Contains(r.stderr, "trusted machine") {
		t.Fatalf("add --protect with nobody to ask: %+v", r)
	}
}

// TestProtectWritesWhatThePersonSaw: an agent machine that changes its rule
// while the card is up does not get the changed rule protected. Otherwise
// the card would say "*.cache" and the person's approval would make an
// agent's "!secrets/" a person's, which undoes the person's "secrets/"
// (decision BM).
func TestProtectWritesWhatThePersonSaw(t *testing.T) {
	decider := &protectDecider{approve: true}

	ws := daemontest.Start(t, "workstation", daemontest.WithProtect(decider))
	box := daemontest.Start(t, "box")

	daemontest.PairAgent(t, ws, box)

	r := run(t, box, nil, "rules", "add", "*.cache")
	if r.code != 0 {
		t.Fatalf("add on the agent machine: %+v", r)
	}

	short := addedID(t, r.stdout)

	id, err := box.Daemon.Rules().ResolveID(t.Context(), short)
	if err != nil {
		t.Fatal(err)
	}

	decider.mu.Lock()
	decider.during = func(req *ladulasv1.RuleProtectRequest) {
		if req.GetPattern() != "*.cache" {
			return
		}

		// The agent machine edits the rule, and the edit reaches the
		// trusted machine, while the person reads the card.
		_, err := box.Daemon.Rules().Update(t.Context(), rules.ActorCLI, id, "!secrets/")
		if err != nil {
			t.Error(err)

			return
		}

		row, _, err := box.Daemon.Rules().Row(t.Context(), id)
		if err != nil {
			t.Error(err)

			return
		}

		_, err = ws.Daemon.Rules().Merge(t.Context(), box.ID(), false, []rules.Row{row})
		if err != nil {
			t.Error(err)
		}
	}
	decider.mu.Unlock()

	r = run(t, box, nil, "rules", "protect", short)
	if r.code == 0 || !strings.Contains(r.stderr, "changed") {
		t.Fatalf("a protection whose rule changed under the card: %+v", r)
	}

	got, err := ws.Daemon.Rules().Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}

	if got.Owner != rules.OwnerAgent || got.Pattern.Source != "!secrets/" {
		t.Fatalf("on the trusted machine: %+v", got)
	}
}
