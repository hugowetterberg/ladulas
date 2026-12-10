package peer_test

import (
	"testing"

	"github.com/hugowetterberg/ladulas/pkg/peer"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// Sync's trusted tier, the one whose git hooks are applied unheld, comes from
// a tier written at pairing and never from the flags of a record paired
// before tiers existed: such a machine syncs, as an agent machine.
func TestSyncTierNeedsAStoredTier(t *testing.T) {
	cases := []struct {
		name   string
		record *storepb.TrustRecord
		tier   string
		syncs  bool
	}{
		{"trusted", &storepb.TrustRecord{Tier: trust.TierToWire(trust.TierTrusted)}, peer.SyncTrusted, true},
		{"this machine an agent", &storepb.TrustRecord{Tier: trust.TierToWire(trust.TierThisAgent)}, peer.SyncTrusted, true},
		{"agent", &storepb.TrustRecord{Tier: trust.TierToWire(trust.TierPeerAgent)}, peer.SyncAgent, true},
		{"old mutual", &storepb.TrustRecord{MayApprove: true, MayRequest: true}, peer.SyncAgent, true},
		{"old approver", &storepb.TrustRecord{MayApprove: true}, peer.SyncAgent, true},
		{"nothing", &storepb.TrustRecord{}, "", false},
	}

	for _, c := range cases {
		tier, syncs := peer.SyncTier(c.record)
		if tier != c.tier || syncs != c.syncs {
			t.Errorf("%s: %q %v, want %q %v", c.name, tier, syncs, c.tier, c.syncs)
		}
	}
}
