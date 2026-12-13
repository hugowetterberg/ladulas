package desktop_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// A machine's facts say who introduced it, and revoking the introducer finds
// the machines it introduced (decision BV).
func TestIntroducedMachinesAreFound(t *testing.T) {
	desk := bridge.PeerView{Name: "desk", Fingerprint: "SHA256:desk"}
	laptop := bridge.PeerView{
		Name: "laptop", Fingerprint: "SHA256:laptop",
		IntroducedBy: "desk", IntroducedByFingerprint: "SHA256:desk",
	}
	phone := bridge.PeerView{Name: "phone", Fingerprint: "SHA256:phone"}

	in := bridge.InstanceView{Peers: []bridge.PeerView{desk, laptop, phone}}

	introduced := desktop.IntroducedHere(in, desk)
	if len(introduced) != 1 || introduced[0].Name != "laptop" {
		t.Errorf("desk introduced %v", introduced)
	}

	if got := desktop.IntroducedHere(in, phone); len(got) != 0 {
		t.Errorf("the phone introduced %v", got)
	}

	found := false

	for _, fact := range desktop.PeerFacts(laptop) {
		if fact.Label == "Introduced by" && fact.Value == "desk" {
			found = true
		}
	}

	if !found {
		t.Error("the laptop's facts do not say desk introduced it")
	}
}
