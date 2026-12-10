package approval

import (
	"context"
	"fmt"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Protecting a sync rule (decision BM).
//
// An ignore rule a person set is one no agent can edit, move or delete, and
// no rule of an agent's undoes. On an agent machine the CLI is the agent, so
// it cannot make a rule a person's; it asks a trusted machine, whose
// ladulas-sync asks here. As with a git hold, nothing but a person answers:
// making a rule a person's is the act of one, and a rule or a grant that
// answered it would let the agent do it after all.

// decideRuleProtect is decide for a protection: a well-formed request goes
// to a person, and that is all.
func (e *Engine) decideRuleProtect(
	ctx context.Context, req *Request, policy *Policy,
) (*ladulasv1.ApprovalResponse, *ladulasv1.SignedApproval) {
	protect := req.Msg.GetRuleProtect()

	if protect == nil || protect.GetRuleId() == "" || protect.GetPattern() == "" ||
		protect.GetMachineFingerprint() == "" {
		return deny(ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE,
			"the request does not say which rule it would protect"), nil
	}

	return e.prompt(ctx, req, policy)
}

func renderRuleProtect(p *Prompt, req *ladulasv1.ApprovalRequest) {
	protect := req.GetRuleProtect()

	machine := protect.GetMachine()
	if machine == "" {
		machine = "an agent machine"
	}

	p.Title = fmt.Sprintf("Protect %s rule %s, as %s asks", protect.GetKind(), protect.GetPattern(), machine)
	p.Subject = protect.GetPattern()

	p.Details = append(p.Details,
		Detail{Label: "Asked by", Value: machine},
		Detail{Label: "Rule", Value: fmt.Sprintf("%s %s", protect.GetKind(), protect.GetPattern())},
		Detail{Label: "Where", Value: ruleWhere(protect)},
	)

	if protect.GetKind() == "ignore" {
		p.Warnings = append(p.Warnings,
			"once it is a person's, no agent can edit, move or delete it, "+
				"and no rule an agent adds re-includes what it ignores; "+
				"only a person can change it afterwards")
	} else {
		p.Warnings = append(p.Warnings,
			"only ignore rules are guarded; this rule stays open to agents")
	}
}

func ruleWhere(protect *ladulasv1.RuleProtectRequest) string {
	switch protect.GetTier() {
	case "parent":
		return "every project in " + protect.GetFolder()
	case "project":
		return fmt.Sprintf("project %s, in %s", protect.GetProject(), protect.GetFolder())
	default:
		return "every project"
	}
}
