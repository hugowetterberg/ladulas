package approval

import (
	"context"
	"fmt"
	"strings"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Git holds (decision BJ).
//
// An agent machine syncs projects with the trusted machines, and sync carries
// a repository's .git/hooks, .git/config and .git/info as files. A hook, or a
// core.sshCommand, written on an agent machine would run on the trusted one
// with its credentials and nobody's say-so. So ladulas-sync on a trusted
// machine receives such an update and does not apply it until somebody has
// looked at that one update.
//
// Unlike every other kind the engine decides, nothing but a person answers:
// no rule, no grant, no "always", and away mode changes nothing, since there
// is nothing to suspend. A large file is approved by pattern because its size
// is the risk; a hook is approved one update at a time because its content
// is.

// decideGitHold is decide for a git hold: a well-formed request goes to a
// person, and that is all.
func (e *Engine) decideGitHold(
	ctx context.Context, req *Request, policy *Policy,
) (*ladulasv1.ApprovalResponse, *ladulasv1.SignedApproval) {
	hold := req.Msg.GetGitHold()

	if hold == nil || hold.GetPath() == "" || hold.GetMachineFingerprint() == "" {
		return deny(ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE,
			"the request does not say which update it would apply"), nil
	}

	return e.prompt(ctx, req, policy)
}

// gitHoldDiffLimit caps the diff a card shows; the sync process caps what it
// sends as well.
const gitHoldDiffLimit = 8000

func renderGitHold(p *Prompt, req *ladulasv1.ApprovalRequest) {
	hold := req.GetGitHold()

	machine := hold.GetMachine()
	if machine == "" {
		machine = "an agent machine"
	}

	verb := "Apply"
	if hold.GetChange() == "delete" {
		verb = "Delete"
	}

	p.Title = fmt.Sprintf("%s %s from %s", verb, hold.GetPath(), machine)
	p.Subject = hold.GetProject()

	p.Details = append(p.Details,
		Detail{Label: "Agent machine", Value: machine},
		Detail{Label: "Project", Value: projectLine(hold)},
		Detail{Label: "File", Value: hold.GetPath()},
		Detail{Label: "Change", Value: changeLine(hold)},
	)

	var runs []string

	for _, c := range hold.GetConfigChanges() {
		p.Details = append(p.Details, Detail{Label: c.GetKey(), Value: configLine(c), Asserted: true})

		if c.GetRunsSomething() {
			runs = append(runs, c.GetKey())
		}
	}

	if diff := hold.GetDiff(); diff != "" {
		p.Details = append(p.Details, Detail{
			Label: "Diff", Value: clip(diff, gitHoldDiffLimit), Asserted: true,
		})
	}

	if len(runs) > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf(
			"this changes what git runs: %s", strings.Join(runs, ", ")))
	}

	if isHookPath(hold.GetPath()) && hold.GetChange() != "delete" {
		p.Warnings = append(p.Warnings,
			"a hook runs on this machine, with its credentials, the next time git calls it")
	}

	if hold.GetTruncated() {
		p.Warnings = append(p.Warnings,
			"the diff was cut short; what is applied is longer than what is shown")
	}

	p.Warnings = append(p.Warnings,
		"approving applies this update only; the next change to the file asks again")
}

// isHookPath reports whether a held path is a hook, or a hooks directory:
// everything held but a repository's .git/config and what is in .git/info.
// That takes in a nested repository's hooks, .git/hooks itself turning into
// a symlink, and a file in the directory the receiving machine's
// core.hooksPath names, such as husky's, which is not below .git at all.
func isHookPath(p string) bool {
	parts := strings.Split(p, "/")

	for i := range len(parts) - 1 {
		if parts[i] == ".git" {
			return parts[i+1] == "hooks"
		}
	}

	return true
}

func projectLine(hold *ladulasv1.GitHoldRequest) string {
	if hold.GetFolderPath() == "" {
		return hold.GetProject()
	}

	return fmt.Sprintf("%s, in %s", hold.GetProject(), hold.GetFolderPath())
}

func changeLine(hold *ladulasv1.GitHoldRequest) string {
	line := hold.GetChange()

	switch line {
	case "add":
		line = "a new file"
	case "change":
		line = "a change to the file this machine has"
	case "delete":
		line = "deletes the file this machine has"
	}

	if hold.GetExecutable() {
		line += ", executable"
	}

	return line
}

func configLine(c *ladulasv1.GitConfigChange) string {
	switch {
	case c.GetOldValue() == "":
		return "set to " + c.GetNewValue()
	case c.GetNewValue() == "":
		return "removed (was " + c.GetOldValue() + ")"
	default:
		return c.GetOldValue() + " → " + c.GetNewValue()
	}
}
