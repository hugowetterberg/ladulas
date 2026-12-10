package integration_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/localapi"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// pairInTier writes the two records a pairing in the given tier would, with
// the tier written down, as a pairing completed since decision BF does. The
// tier is the displaying side's (a's) answer; b records its mirror.
func pairInTier(t *testing.T, a, b *peerInstance, tier trust.Tier) {
	t.Helper()

	record := func(of *peerInstance, tier trust.Tier) *storepb.TrustRecord {
		id := of.app.Vault().Identity()

		return &storepb.TrustRecord{
			Fingerprint:       id.Fingerprint(),
			Name:              of.name,
			IdentityPublicKey: id.PublicKey().Marshal(),
			Addresses:         []string{of.address},
			MayApprove:        tier.PeerMayApprove(),
			MayRequest:        tier.PeerMayRequest(),
			MayUseAllKeys:     tier.AllKeys(),
			Tier:              trust.TierToWire(tier),
			PairedAt:          timestamppb.Now(),
		}
	}

	if err := a.app.Vault().PutPeer(record(b, tier)); err != nil {
		t.Fatal(err)
	}

	if err := b.app.Vault().PutPeer(record(a, tier.Mirror())); err != nil {
		t.Fatal(err)
	}

	a.app.Peer().Reconcile()
	b.app.Peer().Reconcile()
}

// TestATrustedMachineAdministersAnother: decision BF's reversal of K. A
// trusted machine's control calls reach another trusted machine over the peer
// channel; an agent machine's do not, nor does a call that is for somebody at
// the machine, nor does anything from a pairing older than tiers.
func TestATrustedMachineAdministersAnother(t *testing.T) {
	desk := startPeerInstance(t, "desk")
	box := startPeerInstance(t, "box")
	agent := startKeylessInstance(t, "agent")
	old := startPeerInstance(t, "old")

	pairInTier(t, desk, box, trust.TierTrusted)
	pairInTier(t, desk, agent, trust.TierPeerAgent)

	// A pairing from before the tiers: mutual flags, no tier written.
	trustEachOther(t, desk, old)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	onBox := localapi.NewClientOn(desk.control, "box").Control()

	var status *ladulasv1.StatusResponse

	waitFor(t, "the box to answer its status over the peer channel", func() bool {
		resp, err := onBox.Status(ctx, connect.NewRequest(&ladulasv1.StatusRequest{}))
		if err != nil {
			return false
		}

		status = resp.Msg

		return true
	})

	if status.GetInstanceName() != "box" {
		t.Fatalf("the status came from %q, not the box", status.GetInstanceName())
	}

	for _, peer := range status.GetPeers() {
		if peer.GetName() == "desk" && (!peer.GetAdministers() ||
			trust.TierFromWire(peer.GetTier()) != trust.TierTrusted) {
			t.Errorf("the box records the desk as %v, administers %v",
				peer.GetTier(), peer.GetAdministers())
		}
	}

	// Something the box's own person does: refused before it reaches it.
	_, err := onBox.Unlock(ctx, connect.NewRequest(&ladulasv1.UnlockRequest{}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("an unlock over the peer channel answered %v", err)
	}

	// The rules may be read from another trusted machine but not written:
	// a phone is a trusted machine too, and decision BC keeps rule writing
	// off the peer channel.
	if _, err := onBox.ToolRules(ctx, connect.NewRequest(
		&ladulasv1.ToolRulesRequest{})); err != nil {
		t.Errorf("reading the box's tool rules over the peer channel: %v", err)
	}

	_, err = onBox.SaveToolRule(ctx, connect.NewRequest(&ladulasv1.SaveToolRuleRequest{
		Rule: &ladulasv1.ToolRule{Id: "planted", Effect: "allow", MatchJson: `{"tool":"**"}`},
	}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a tool rule saved over the peer channel answered %v", err)
	}

	_, err = onBox.DeleteToolRule(ctx, connect.NewRequest(
		&ladulasv1.DeleteToolRuleRequest{Id: "anything"}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("a tool rule deleted over the peer channel answered %v", err)
	}

	_, err = onBox.SetReadOnlyAutoApprove(ctx, connect.NewRequest(
		&ladulasv1.SetReadOnlyAutoApproveRequest{Enabled: true}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("read-only auto-approval set over the peer channel answered %v", err)
	}

	// The agent machine asks the desk to administer it: refused there.
	waitFor(t, "the agent's link to the desk", func() bool {
		_, err := localapi.NewClientOn(agent.control, "desk").Control().Status(ctx,
			connect.NewRequest(&ladulasv1.StatusRequest{}))

		return connect.CodeOf(err) == connect.CodePermissionDenied
	})

	// And the desk may administer the agent machine.
	waitFor(t, "the agent machine to answer the desk", func() bool {
		resp, err := localapi.NewClientOn(desk.control, "agent").Control().Status(ctx,
			connect.NewRequest(&ladulasv1.StatusRequest{}))

		return err == nil && resp.Msg.GetInstanceName() == "agent"
	})

	// A pairing older than tiers is not admitted, whatever its flags say.
	waitFor(t, "the old pairing to be refused", func() bool {
		_, err := localapi.NewClientOn(desk.control, "old").Control().Status(ctx,
			connect.NewRequest(&ladulasv1.StatusRequest{}))

		return connect.CodeOf(err) == connect.CodePermissionDenied
	})
}
