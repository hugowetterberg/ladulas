package app

import (
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// TestIsTrustedMachine: sync's CLI is a person only where the pairings say
// this machine is a trusted one (decision BM), and the answer when they do
// not say is "not trusted".
func TestIsTrustedMachine(t *testing.T) {
	tiered := func(tier trust.Tier) *storepb.TrustRecord {
		return &storepb.TrustRecord{Tier: trust.TierToWire(tier)}
	}

	cases := []struct {
		name    string
		records []*storepb.TrustRecord
		want    bool
	}{
		{"no pairings", nil, false},
		{"paired with a trusted machine", []*storepb.TrustRecord{tiered(trust.TierTrusted)}, true},
		{"answers for an agent machine", []*storepb.TrustRecord{tiered(trust.TierPeerAgent)}, true},
		{"an agent machine", []*storepb.TrustRecord{tiered(trust.TierThisAgent)}, false},
		{
			"the agent side of one pairing and the trusted side of another",
			[]*storepb.TrustRecord{tiered(trust.TierTrusted), tiered(trust.TierThisAgent)}, false,
		},
		{
			"only a pairing from before tiers",
			[]*storepb.TrustRecord{{MayApprove: true, MayRequest: true}}, false,
		},
		{
			"a pre-tier pairing that reads as this agent",
			[]*storepb.TrustRecord{tiered(trust.TierTrusted), {MayApprove: true}}, false,
		},
	}

	for _, c := range cases {
		if got := isTrustedMachine(c.records); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
