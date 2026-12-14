package app

import "testing"

// Where a resolution runs, automatically: here with credentials of its own,
// on a holder that is up without them whatever the pairings say, and by the
// tier only when no holder is up (decision BF, amended 2026-12-14).
func TestWhereAResolutionRuns(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		owns, holderUp, agent, there bool
	}{
		{name: "credentials of its own", owns: true, holderUp: true, agent: true, there: false},
		{name: "nothing of its own, a holder up, trusted by pairings", holderUp: true, there: true},
		{name: "nothing of its own, a holder up, an agent machine", holderUp: true, agent: true, there: true},
		{name: "nothing of its own, no holder, an agent machine", agent: true, there: true},
		{name: "nothing of its own, no holder, trusted", there: false},
	} {
		if got := resolveOnHolder(tc.owns, tc.holderUp, tc.agent); got != tc.there {
			t.Errorf("%s: on the holder = %v, want %v", tc.name, got, tc.there)
		}
	}
}
