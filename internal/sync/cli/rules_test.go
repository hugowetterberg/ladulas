package cli_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
)

func TestRulesCommands(t *testing.T) {
	a := daemontest.Start(t, "a")

	r := run(t, a, nil, "rules", "add", "*.log")
	if r.code != 0 || !strings.HasPrefix(r.stdout, "Added ignore rule ") {
		t.Fatalf("add: %+v", r)
	}

	id := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(r.stdout), "Added ignore rule "), ".")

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

	pid := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(r.stdout), "Added ignore rule "), ".")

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
