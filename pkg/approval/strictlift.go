package approval

import (
	"context"
	"fmt"
	"strings"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// Lifting strict from a secret or a folder of them (decision BP).
//
// A strict secret is one a person decides every resolution of. Marking one
// strict needs nobody, since it only sends more to a person; lifting it
// would let a rule hand the secret over again, and if a process running as
// the user could do that by itself, the mark would stop nothing it was put
// there to stop. So a lift is a request, and as with a git hold or a rule
// protection, only a person answers it: no rule, no grant, and away mode
// does not change that.

// decideStrictLift is decide for a lift: a well-formed request goes to a
// person, and that is all.
func (e *Engine) decideStrictLift(
	ctx context.Context, req *Request, policy *Policy,
) (*ladulasv1.ApprovalResponse, *ladulasv1.SignedApproval) {
	lift := req.Msg.GetStrictLift()

	if lift == nil || lift.GetTarget() == "" {
		return deny(ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE,
			"the request does not say which mark it would lift"), nil
	}

	return e.prompt(ctx, req, policy)
}

func renderStrictLift(p *Prompt, req *ladulasv1.ApprovalRequest) {
	lift := req.GetStrictLift()
	target := lift.GetTarget()

	if addr := lift.GetVaultAddr(); addr != "" {
		renderVaultLift(p, lift)

		return
	}

	if lift.GetFolder() {
		p.Title = "Lift strict from the folder " + target
		p.Details = append(p.Details, Detail{Label: "Folder", Value: target + " and everything below it"})
	} else {
		p.Title = "Lift strict from the secret " + target
		p.Details = append(p.Details, Detail{Label: "Secret", Value: target})
	}

	p.Subject = target

	covered := lift.GetCovered()

	switch {
	case len(covered) == 0:
		p.Details = append(p.Details, Detail{Label: "Covers", Value: "no secret stored today"})
	case len(covered) <= 10:
		p.Details = append(p.Details, Detail{Label: "Covers", Value: strings.Join(covered, ", ")})
	default:
		p.Details = append(p.Details, Detail{Label: "Covers", Value: fmt.Sprintf(
			"%s and %d more", strings.Join(covered[:10], ", "), len(covered)-10)})
	}

	if still := lift.GetStillCoveredBy(); len(still) > 0 {
		p.Details = append(p.Details, Detail{Label: "Still strict under", Value: strings.Join(still, ", ")})
	}

	p.Warnings = append(p.Warnings,
		"once it is lifted, a rule can hand these secrets over without asking anybody; "+
			"while it is strict a person decides every request for them")
}

// renderVaultLift is the card for lifting a mark on a Vault path (decision
// BP, step 5). What it covers is what has been seen: Ladulås cannot list
// Vault, so a folder may cover more than the card can name.
func renderVaultLift(p *Prompt, lift *ladulasv1.StrictLiftRequest) {
	ref := "vault://" + lift.GetTarget()

	if lift.GetFolder() {
		p.Title = "Lift strict from the Vault folder " + ref
		p.Details = append(p.Details, Detail{Label: "Folder", Value: ref + " and every path below it"})
	} else {
		p.Title = "Lift strict from the Vault path " + ref
		p.Details = append(p.Details, Detail{Label: "Path", Value: ref})
	}

	p.Subject = ref
	p.Details = append(p.Details, Detail{Label: "Vault", Value: lift.GetVaultAddr()})

	covered := lift.GetCovered()

	switch {
	case len(covered) == 0:
		p.Details = append(p.Details, Detail{Label: "Covers", Value: "no path read here yet"})
	case len(covered) <= 10:
		p.Details = append(p.Details, Detail{Label: "Covers", Value: strings.Join(covered, ", ")})
	default:
		p.Details = append(p.Details, Detail{Label: "Covers", Value: fmt.Sprintf(
			"%s and %d more", strings.Join(covered[:10], ", "), len(covered)-10)})
	}

	if still := lift.GetStillCoveredBy(); len(still) > 0 {
		p.Details = append(p.Details, Detail{Label: "Still strict under", Value: strings.Join(still, ", ")})
	}

	p.Warnings = append(p.Warnings,
		"once it is lifted, a rule can hand these Vault secrets over without asking anybody; "+
			"while it is strict a person decides every request for them")
}
