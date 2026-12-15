package desktop_test

import (
	"slices"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

func instance() bridge.InstanceView {
	return bridge.InstanceView{
		Name:        "guppy",
		Fingerprint: localFingerprint,
		Keys:        []bridge.KeyView{*testKey()},
		Peers:       []bridge.PeerView{{Name: "buildbox", Fingerprint: peerFingerprint, State: "connected"}},
		Recent:      []bridge.ActivityView{{Title: "Sign a commit", Outcome: "approved"}},
		Lock:        &bridge.LockView{State: bridge.StateUnlocked},
	}
}

var (
	home     = desktop.Route{Name: desktop.RouteHome}
	keys     = desktop.Route{Name: desktop.RouteKeys}
	settings = desktop.Route{Name: desktop.RouteSettings}
	activity = desktop.Route{Name: desktop.RouteActivity}
)

// TestAnEventRepaintsOnlyThePagesThatLayItOut is the topic table: for each
// page, which changes build it again and which leave it where it is.
func TestAnEventRepaintsOnlyThePagesThatLayItOut(t *testing.T) {
	cases := []struct {
		name   string
		route  desktop.Route
		topic  desktop.Topic
		change func(*bridge.InstanceView)
		want   bool
	}{
		{"nothing new", home, desktop.TopicPeers, func(*bridge.InstanceView) {}, false},
		{"a machine on Home", home, desktop.TopicPeers, func(in *bridge.InstanceView) {
			in.Peers[0].State = "offline"
		}, true},
		{"a machine on Keys", keys, desktop.TopicPeers, func(in *bridge.InstanceView) {
			in.Peers[0].State = "offline"
		}, false},
		{"a machine on Settings", settings, desktop.TopicPeers, func(in *bridge.InstanceView) {
			in.Peers[0].State = "offline"
		}, false},
		{"a grant used, on Home", home, desktop.TopicGrants, func(in *bridge.InstanceView) {
			in.Grants = []bridge.GrantSummaryView{{
				ID: "g1", Description: "Sign commits", UseCount: 2,
				Uses: []bridge.GrantUseView{{RequestID: "r2", Kind: "git_sign"}},
			}}
		}, false},
		{"a grant extended, on Home", home, desktop.TopicGrants, func(in *bridge.InstanceView) {
			in.Grants = []bridge.GrantSummaryView{{
				ID: "g1", Description: "Sign commits", UseCount: 1, ExpiresAt: "later",
			}}
		}, true},
		{"a decision, on Home", home, desktop.TopicActivity, func(in *bridge.InstanceView) {
			in.Recent = nil
		}, false},
		{"a decision, on Activity", activity, desktop.TopicActivity, func(in *bridge.InstanceView) {
			in.Recent = nil
		}, true},
		{"a key offered, on Home", home, desktop.TopicKeys, func(in *bridge.InstanceView) {
			in.Offers = []bridge.KeyOfferView{{ID: "offer"}}
		}, true},
		{"a key stored, on Home", home, desktop.TopicKeys, func(in *bridge.InstanceView) {
			in.Keys = nil
		}, false},
		{"a key parked, on Keys", keys, desktop.TopicKeys, func(in *bridge.InstanceView) {
			in.LocalKeys = []bridge.LocalKeyView{{Fingerprint: "SHA256:parked"}}
		}, true},
		{"the listen setting", settings, desktop.TopicSettings, func(in *bridge.InstanceView) {
			in.Listen = &bridge.ListenView{Spec: "auto"}
		}, true},
		{"the tunnel", settings, desktop.TopicSettings, func(in *bridge.InstanceView) {
			in.Tunnel = &bridge.TunnelView{Enabled: true}
		}, true},
		{"unlock at login", settings, desktop.TopicSettings, func(in *bridge.InstanceView) {
			in.UnlockAtLogin = &bridge.UnlockAtLoginView{Enrolled: true}
		}, true},
		{"a child", settings, desktop.TopicChildren, func(in *bridge.InstanceView) {
			in.Children = []bridge.ChildView{{Name: "sync", State: "restarting"}}
		}, true},
		{"the store locked, on Settings", settings, desktop.TopicLock, func(in *bridge.InstanceView) {
			in.Lock = &bridge.LockView{State: bridge.StateLocked}
		}, true},
		{"nobody here, on Settings", settings, desktop.TopicLock, func(in *bridge.InstanceView) {
			in.Away = true
		}, false},
		{"the store locked, on Home", home, desktop.TopicLock, func(in *bridge.InstanceView) {
			in.Lock = &bridge.LockView{State: bridge.StateLocked}
		}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := instance()
			before.Grants = []bridge.GrantSummaryView{{ID: "g1", Description: "Sign commits", UseCount: 1}}

			after := instance()
			after.Grants = slices.Clone(before.Grants)
			after.Peers = slices.Clone(before.Peers)
			tc.change(&after)

			if got := desktop.Repaint(tc.route, tc.topic, before, after); got != tc.want {
				t.Errorf("repaint is %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTheScreensThatOwnTheirDataAreNeverRebuilt: a request card, one decision
// and a pairing being set up are not built again by an event, whatever it
// changed.
func TestTheScreensThatOwnTheirDataAreNeverRebuilt(t *testing.T) {
	moved := instance()
	moved.Recent = nil
	moved.Peers = nil
	moved.Keys = nil
	moved.Pending = []bridge.PendingView{{ID: "req"}}

	for _, route := range []desktop.Route{
		{Name: desktop.RoutePair},
		{Name: desktop.RouteRequest, ID: "req"},
		{Name: desktop.RouteActivity, ID: "decision"},
	} {
		if desktop.Live(route) {
			t.Errorf("%+v is live", route)
		}

		for _, topic := range []desktop.Topic{
			desktop.TopicActivity, desktop.TopicPeers, desktop.TopicKeys, desktop.TopicPending,
		} {
			if desktop.Repaint(route, topic, instance(), moved) {
				t.Errorf("%+v was rebuilt for %v", route, topic)
			}
		}
	}
}

// TestTopicsFollowTheWindow: hidden, the window watches only what the tray
// draws; shown, the sidebar's topics and the page's join, each once.
func TestTopicsFollowTheWindow(t *testing.T) {
	if got := desktop.TopicsFor(keys, false); !slices.Equal(got, desktop.GlobalTopics) {
		t.Errorf("a hidden window watches %v", got)
	}

	shown := desktop.TopicsFor(keys, true)

	for _, want := range append(slices.Clone(desktop.WindowTopics), desktop.PageTopics(keys)...) {
		if !slices.Contains(shown, want) {
			t.Errorf("the Keys page does not watch %v", want)
		}
	}

	if slices.Contains(shown, desktop.TopicGrants) {
		t.Error("the Keys page watches grants, which it does not draw")
	}

	seen := map[desktop.Topic]bool{}

	for _, topic := range desktop.TopicsFor(home, true) {
		if seen[topic] {
			t.Errorf("%v is asked for twice", topic)
		}

		seen[topic] = true
	}
}

// TestAMachinesPageFollowsItsMachine: the page is built again when its own
// machine changes, such as going offline, and not when another one does.
func TestAMachinesPageFollowsItsMachine(t *testing.T) {
	route := desktop.Route{Name: desktop.RoutePeer, ID: peerFingerprint}

	drawn := instance()
	if len(drawn.Peers) == 0 {
		t.Fatal("the instance has no machines")
	}

	gone := instance()
	gone.Peers = slices.Clone(gone.Peers)

	for i := range gone.Peers {
		if gone.Peers[i].Fingerprint == peerFingerprint {
			gone.Peers[i].State = "offline"
		}
	}

	if !desktop.Repaint(route, desktop.TopicPeers, drawn, gone) {
		t.Error("the machine's page was not built again for its machine going offline")
	}

	other := instance()
	other.Peers = append(slices.Clone(other.Peers), bridge.PeerView{Name: "other", Fingerprint: "SHA256:other"})

	if desktop.Repaint(route, desktop.TopicPeers, drawn, other) {
		t.Error("the machine's page was built again for another machine")
	}
}
