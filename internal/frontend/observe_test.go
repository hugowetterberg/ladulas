package frontend_test

import (
	"reflect"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// No relative time reaches the window's model (decision CE). A view that
// carried "in 4h 31m" or "last seen 4m ago" would be wrong a minute after the
// event that brought it, and the same topic applied again later would differ
// with nothing having happened — which is a page built again every minute.
// So the model holds instants, and the same event applied at any time leaves
// the same view; how long ago or how long left is the drawer's to say.
func TestApplyObservedCarriesNoRelativeTime(t *testing.T) {
	// Both half a second short of the next minute, so that anything worked
	// out against the clock reads differently a second later: "4m ago"
	// becomes "5m ago", "in 4h 32m" becomes "in 4h 31m".
	now := time.Now()
	seen := now.Add(-(5*time.Minute - 500*time.Millisecond))
	expires := now.Add(4*time.Hour + 31*time.Minute + 30*time.Second)

	peers := &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Peers{
		Peers: &ladulasv1.ObservedPeers{Peers: []*ladulasv1.PeerStatus{{
			Name:        "phone",
			Fingerprint: "SHA256:phone",
			MayApprove:  true,
			LastSeenAt:  timestamppb.New(seen),
		}}},
	}}
	keys := &ladulasv1.ObserveEvent{State: &ladulasv1.ObserveEvent_Keys{
		Keys: &ladulasv1.ObservedKeys{Local: []*ladulasv1.LocalKeyInfo{{
			Fingerprint: "SHA256:parked",
			AddedAt:     timestamppb.New(seen),
			ExpiresAt:   timestamppb.New(expires),
		}}},
	}}

	var first bridge.InstanceView

	frontend.ApplyObserved(&first, peers)
	frontend.ApplyObserved(&first, keys)

	phone := first.Peers[0]
	if phone.State != "last seen" {
		t.Errorf("the phone's state is %q, with an age in it", phone.State)
	}

	if at, err := time.Parse(time.RFC3339, phone.LastSeenAt); err != nil || !at.Equal(seen.Truncate(time.Second)) {
		t.Errorf("the phone was last seen at %q (%v)", phone.LastSeenAt, err)
	}

	if state := phone.StateAt(seen.Add(time.Hour)); state != "last seen 1h ago" {
		t.Errorf("an hour on, the phone is drawn %q", state)
	}

	if want := expires.Local().Format(time.RFC1123); first.LocalKeys[0].Expires != want {
		t.Errorf("the parked key expires %q, want %q", first.LocalKeys[0].Expires, want)
	}

	time.Sleep(1100 * time.Millisecond)

	var again bridge.InstanceView

	frontend.ApplyObserved(&again, peers)
	frontend.ApplyObserved(&again, keys)

	if !reflect.DeepEqual(first, again) {
		t.Errorf("the same events a second apart made different views:\n%+v\n%+v", first, again)
	}
}
