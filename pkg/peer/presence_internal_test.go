package peer

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
	"github.com/hugowetterberg/ladulas/pkg/transport"
	"github.com/hugowetterberg/ladulas/pkg/trust"
)

// A phone is never dialled, so everything a surface can say about whether it is
// there comes from what it did on its own: collecting what is parked for it,
// announcing its keys. This is that path, and
// before it existed a phone somebody had just used was reported as one nothing
// had ever heard from.
func TestPeerStatusOfADeviceThatComesToUs(t *testing.T) {
	t.Parallel()

	node := &Node{
		links:      map[string]*link{},
		reached:    map[string]*reach{},
		seen:       map[string]time.Time{},
		collecting: map[string]int{},
	}

	phone := &storepb.TrustRecord{
		Fingerprint: "SHA256:phone",
		Name:        "iPhone",
		MayApprove:  true,
	}

	// Nothing yet. The absence has to be an absence rather than a zero time on
	// the wire, because a nil timestamp reads as 1970 on the other side.
	status := node.peerStatus(phone)

	if status.GetOnline() {
		t.Error("a phone nothing has heard from is reported as online")
	}

	if status.GetLastSeenAt() != nil {
		t.Errorf("a phone nothing has heard from carries a last-seen of %v",
			status.GetLastSeenAt().AsTime())
	}

	// It read a document, or announced its keys, or polled once and hung up.
	node.saw(phone.GetFingerprint())

	status = node.peerStatus(phone)

	if status.GetOnline() {
		t.Error("a phone that made one call is reported as still connected")
	}

	if status.GetLastSeenAt() == nil {
		t.Fatal("a call from a phone was not recorded")
	}

	if since := time.Since(status.GetLastSeenAt().AsTime()); since > time.Minute {
		t.Errorf("the recorded contact is %s old", since)
	}

	// And a call it is holding open is as connected as a device that does not
	// listen ever gets.
	release := node.holding(phone.GetFingerprint(), false)

	if !node.peerStatus(phone).GetOnline() {
		t.Error("a phone holding a poll open is not reported as connected")
	}

	release()

	if node.peerStatus(phone).GetOnline() {
		t.Error("a phone that hung up is still reported as connected")
	}

	if node.peerStatus(phone).GetLastSeenAt() == nil {
		t.Error("hanging up lost when the phone was last here")
	}
}

// Two calls at once are one presence, and the first of them ending does not make
// the peer disappear while the second is still open.
func TestHoldingCountsCalls(t *testing.T) {
	t.Parallel()

	node := &Node{
		seen:       map[string]time.Time{},
		collecting: map[string]int{},
	}

	first := node.holding("SHA256:phone", false)
	second := node.holding("SHA256:phone", false)

	first()

	if holding, _, _ := node.presence("SHA256:phone"); !holding {
		t.Error("a peer with a call still open is reported as gone")
	}

	second()

	if holding, _, _ := node.presence("SHA256:phone"); holding {
		t.Error("a peer that ended both calls is still reported as holding one")
	}
}

// A phone with the tunnel on collects through this instance's tunnel listener
// whenever the race gives it the tunnel (decision BA), and its held call is
// described by the path it came in on. Until phones carried tunnel clients
// every held call was called direct without looking. One direct call among
// the held ones is enough to say direct, since that path is plainly working.
func TestAHeldCallSaysWhichPathItCameIn(t *testing.T) {
	t.Parallel()

	node := &Node{
		links:               map[string]*link{},
		reached:             map[string]*reach{},
		seen:                map[string]time.Time{},
		collecting:          map[string]int{},
		collectingTunnelled: map[string]int{},
	}

	phone := &storepb.TrustRecord{
		Fingerprint: "SHA256:phone",
		Name:        "iPhone",
		MayApprove:  true,
	}

	tunnelled := node.holding(phone.GetFingerprint(), true)

	// No server here to ask how it sees the client, so relayed, which is the
	// conservative word.
	if path := node.peerStatus(phone).GetPath(); path != trust.PathTunnelRelayed {
		t.Errorf("a call held through the tunnel reads path %q", path)
	}

	direct := node.holding(phone.GetFingerprint(), false)

	if path := node.peerStatus(phone).GetPath(); path != trust.PathDirect {
		t.Errorf("a direct call beside a tunnelled one reads path %q", path)
	}

	direct()
	tunnelled()

	if holding, _, _ := node.presence(phone.GetFingerprint()); holding {
		t.Error("a phone that hung up is still holding a call")
	}
}

// A machine that syncs with this one holds a stream open for as long as the
// pair is up, and while it does it is connected: the peer table has to say so,
// or it calls a machine "listening" that the sync view calls connected. Before
// the sync door registered its calls with holding, that is exactly what an
// agent machine that only asks this instance to approve read as all day.
func TestASyncStreamIsPresence(t *testing.T) {
	t.Parallel()

	agent := &storepb.TrustRecord{
		Fingerprint: "SHA256:agent",
		Name:        "goldie",
		MayRequest:  true,
		Tier:        trust.TierToWire(trust.TierPeerAgent),
	}

	node := tunnelNode(&memoryStore{records: []*storepb.TrustRecord{agent}}, nil)
	node.reached = map[string]*reach{}
	node.seen = map[string]time.Time{}
	node.collecting = map[string]int{}
	node.collectingTunnelled = map[string]int{}

	inStream := make(chan struct{})
	hangUp := make(chan struct{})

	handler := node.syncHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(inStream)
		<-hangUp
	}))

	req := httptest.NewRequest(http.MethodPost,
		"http://peer"+SyncPrefix+"peer.v1.SyncService/Stream", http.NoBody)
	req = req.WithContext(transport.WithPeer(req.Context(),
		&transport.PeerIdentity{Fingerprint: agent.GetFingerprint()}))

	served := make(chan struct{})

	go func() {
		defer close(served)

		handler.ServeHTTP(httptest.NewRecorder(), req)
	}()

	<-inStream

	if !node.peerStatus(agent).GetOnline() {
		t.Error("a machine holding a sync stream open is not reported as connected")
	}

	close(hangUp)
	<-served

	status := node.peerStatus(agent)

	if status.GetOnline() {
		t.Error("a machine whose sync stream ended is still reported as connected")
	}

	if status.GetLastSeenAt() == nil {
		t.Error("the sync stream was not recorded as contact")
	}
}
