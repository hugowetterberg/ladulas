package desktop

import "github.com/hugowetterberg/ladulas/pkg/bridge"

// DecisionOf is what was done about a request opened again out of the log
// (§18): the block under the card, in the card's own vocabulary rather than
// a panel of its own. The row that was clicked already said the outcome;
// what the screen is for is the card above this.
//
// When is the instant the bridge rendered when it has one, and its wall
// clock otherwise, as the viewer drew it.
func DecisionOf(detail bridge.ActivityDetailView) []Fact {
	when := detail.WhenAt
	if when == "" {
		when = detail.When
	}

	return appendFact(nil,
		Fact{Label: "Outcome", Value: detail.Outcome},
		Fact{Label: "When", Value: when},
		Fact{Label: "Decided", Value: detail.Decided},
		Fact{Label: "Reason", Value: detail.Reason})
}
