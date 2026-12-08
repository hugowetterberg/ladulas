package desktop

import (
	"strconv"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Home's grant and delegation rows, beyond their titles (decision P), in the
// viewer's words.

// Covered is what a grant has covered, folded up behind it: a signature a
// delegation allowed is something the grant did rather than an event of its
// own, so a grant used two hundred times is one row that says two hundred.
type Covered struct {
	// Title is the fold's row, empty when there is nothing to fold.
	Title string
	Lines []string
	// Note is said inside the fold, or instead of it when uses were
	// counted and none reported in detail.
	Note string
}

// CoveredOf is a grant's fold.
func CoveredOf(grant bridge.GrantSummaryView) Covered {
	if len(grant.Uses) == 0 {
		if grant.UseCount > 0 {
			return Covered{Note: "Nothing has been reported in detail yet."}
		}

		return Covered{}
	}

	c := Covered{Title: "What it covered"}
	if grant.UseCount != 1 {
		c.Title += " (" + strconv.Itoa(grant.UseCount) + ")"
	}

	for _, use := range grant.Uses {
		line := use.When + " · " + use.Kind
		if use.Subject != "" {
			line += " · " + use.Subject
		}

		c.Lines = append(c.Lines, line)
	}

	// What the requester says it did, not what this instance decided: the
	// distinction is §18's.
	if grant.Delegated {
		c.Note = "Reported by the machine that holds the delegation."
	}

	return c
}

// Unreported says how much done under a delegation its approver has not been
// told about, which is a machine that has been out of touch rather than a
// fault. Empty when it has been told everything.
func Unreported(item bridge.DelegationSummaryView) string {
	if item.Unreported == 0 {
		return ""
	}

	return strconv.Itoa(item.Unreported) + " of those have not been reported to " +
		item.Approver + " yet."
}
