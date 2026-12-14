package peer

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/approval"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// A keyless machine's commit, signed by the machine holding the key, reaches
// the holder's phone when nobody is at the holder (decision BY): the phone is
// asked whether the holder may sign for the machine borrowing, sees which one
// that is, and a promise made there is placed on the holder, which answers the
// next commit from it without asking the phone again.
func TestABorrowedSignatureReachesTheHoldersPhone(t *testing.T) {
	holder := newInstance(t, "guppy")
	borrower := newInstance(t, "horatio")
	phone := newPhone(t, "iphone")

	pair(t, holder, borrower)
	scanQR(t, holder, phone)

	// Nobody at either machine: the phone is the only approver left.
	borrower.drop()
	holder.drop()

	key := holder.keys.generate(t, "work")
	holder.allowKey(t, borrower.identity.Fingerprint(), key.GetFingerprint())

	waitForOfferedKey(t, borrower, key.GetFingerprint())

	phone.human.set(&approval.Answer{
		Decision:   ladulasv1.Decision_DECISION_APPROVE,
		Reason:     "approved on the phone",
		GrantTTL:   time.Hour,
		GrantReach: approval.GrantReachMachine,
	}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	object := commitObject("a commit made on the headless box")

	signed := make(chan *ladulasv1.RemoteSignResponse, 1)

	go func() {
		resp, err := borrower.node.RemoteSign(ctx, signRequest(key, object), object, true)
		if err != nil {
			t.Errorf("remote sign: %v", err)
		}

		signed <- resp
	}()

	// A phone on a build that does not draw the relay is handed nothing.
	waitForRelayedParked(t, holder, phone.identity.Fingerprint())

	if old := holder.node.pendingApprovals(phone.identity.Fingerprint(), false); len(old) != 0 {
		t.Fatalf("a collector that does not draw the relay was handed %d requests", len(old))
	}

	if err := phone.node.Collect(ctx, 5*time.Second); err != nil {
		t.Fatalf("collect: %v", err)
	}

	select {
	case resp := <-signed:
		if len(resp.GetSignature()) == 0 {
			t.Fatal("the phone's approval produced no signature")
		}
	case <-ctx.Done():
		t.Fatal("the signature was never made")
	}

	shown := phone.human.last()
	if shown == nil {
		t.Fatal("the phone was never asked")
	}

	if shown.Msg.GetRequester().GetName() != "guppy" {
		t.Errorf("the phone was told the requester is %q, want the holder", shown.Msg.GetRequester().GetName())
	}

	if shown.Msg.GetRelay().GetOrigin().GetInstanceId() != borrower.identity.Fingerprint() ||
		!shown.Msg.GetRelay().GetRelaySigns() {
		t.Errorf("the phone was told the request started at %q, signed there %v",
			shown.Msg.GetRelay().GetOrigin().GetInstanceId(), shown.Msg.GetRelay().GetRelaySigns())
	}

	if !strings.HasPrefix(shown.Prompt.Title, "Git signature for horatio") {
		t.Errorf("the phone's card is titled %q", shown.Prompt.Title)
	}

	if shown.GrantMachine != "horatio" {
		t.Errorf("the phone offered a promise to %q, want horatio", shown.GrantMachine)
	}

	if shown.Origin != approval.OriginPeer {
		t.Errorf("the phone took it as origin %v", shown.Origin)
	}

	// The promise made on the phone is kept on guppy, about horatio: the next
	// commit is signed with nobody asked.
	asked := phone.human.count()

	object = commitObject("the next commit")

	resp, err := borrower.node.RemoteSign(ctx, signRequest(key, object), object, true)
	if err != nil {
		t.Fatalf("remote sign under the promise: %v", err)
	}

	if len(resp.GetSignature()) == 0 {
		t.Fatal("the promise placed on guppy did not cover the next commit")
	}

	if phone.human.count() != asked {
		t.Error("the phone was asked again about a commit its promise covered")
	}
}

// A request for a decision about a key the peer holds itself is passed on as
// well: the phone is the same person's, whichever machine holds the key.
func TestADecisionForAPeerIsPassedOn(t *testing.T) {
	holder := newInstance(t, "guppy")
	phone := newPhone(t, "iphone")

	scanQR(t, holder, phone)
	holder.drop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	msg := gitRequest()
	msg.Requester = &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio", Name: "horatio"}
	msg.PayloadSha256 = []byte("the commit")

	done := make(chan struct{})

	go func() {
		defer close(done)

		if _, _, err := holder.engine.SubmitPeer(ctx, msg, nil); err != nil {
			t.Error(err)
		}
	}()

	waitForRelayedParked(t, holder, phone.identity.Fingerprint())

	<-done
}

func waitForRelayedParked(t *testing.T, holder *instance, phone string) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for {
		holder.node.mu.Lock()

		found := false

		for _, entry := range holder.node.parked {
			found = found || (entry.peer == phone && entry.relayed)
		}

		holder.node.mu.Unlock()

		if found {
			return
		}

		if time.Now().After(deadline) {
			t.Fatal("the request was never parked for the phone")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// placingScreen is a screen on the phone that waits until the card names every
// place it expects, then approves with the promise kept on the one it was told.
type placingScreen struct {
	places int
	place  func() string

	mu    sync.Mutex
	asked int
	shown []approval.GrantPlace
}

func (s *placingScreen) ID() string {
	return "phone screen"
}

func (s *placingScreen) LocalPrompt() {}

func (s *placingScreen) Decide(ctx context.Context, req *approval.Request) (*approval.Answer, error) {
	s.mu.Lock()
	s.asked++
	s.mu.Unlock()

	for len(req.GrantPlaces()) < s.places {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}

	s.mu.Lock()
	s.shown = req.GrantPlaces()
	s.mu.Unlock()

	return &approval.Answer{
		Decision:   ladulasv1.Decision_DECISION_APPROVE,
		Reason:     "approved on the phone",
		GrantTTL:   time.Hour,
		GrantReach: approval.GrantReachMachine,
		GrantPlace: s.place(),
	}, nil
}

// One commit reaching the phone through two holders of the key is one card
// there, offering both holders as the place for the promise; the answer goes to
// the one picked, and that holder answers the next commit from it (decision BY).
func TestARequestThroughTwoHoldersIsOneCardOnThePhone(t *testing.T) {
	requester := newInstance(t, "horatio")
	deskA := newInstance(t, "desk-a")
	deskB := newInstance(t, "desk-b")
	phone := newPhone(t, "iphone")

	pair(t, deskA, requester)
	pair(t, deskB, requester)
	scanQR(t, deskA, phone)
	scanQR(t, deskB, phone)

	requester.drop()
	deskA.drop()
	deskB.drop()
	phone.drop()

	key := deskA.keys.generate(t, "work")
	deskA.keys.handOver(t, deskB.keys, key)

	deskA.allowKey(t, requester.identity.Fingerprint(), key.GetFingerprint())
	deskB.allowKey(t, requester.identity.Fingerprint(), key.GetFingerprint())

	waitForHolders(t, requester, key.GetFingerprint(), 2)

	screen := &placingScreen{places: 2, place: deskB.identity.Fingerprint}
	phone.engine.Register(screen)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	object := commitObject("a commit")
	signed := make(chan *ladulasv1.RemoteSignResponse, 1)

	go func() {
		resp, err := requester.node.RemoteSign(ctx, signRequest(key, object), object, true)
		if err != nil {
			t.Errorf("remote sign: %v", err)
		}

		signed <- resp
	}()

	waitForRelayedParked(t, deskA, phone.identity.Fingerprint())
	waitForRelayedParked(t, deskB, phone.identity.Fingerprint())

	if err := phone.node.Collect(ctx, 5*time.Second); err != nil {
		t.Fatalf("collect: %v", err)
	}

	select {
	case resp := <-signed:
		if len(resp.GetSignature()) == 0 {
			t.Fatal("approved without a signature")
		}
	case <-ctx.Done():
		t.Fatal("the signature was never made")
	}

	screen.mu.Lock()
	asked, shown := screen.asked, screen.shown
	screen.mu.Unlock()

	if asked != 1 {
		t.Errorf("the phone's screen was asked %d times, want once", asked)
	}

	if len(shown) != 2 {
		t.Errorf("the card offered %d places, want both holders: %+v", len(shown), shown)
	}

	// The promise is on desk-b: it answers the next commit with nobody asked,
	// and desk-a, which holds no promise, has nobody to ask.
	object = commitObject("the next commit")

	resp, err := requester.node.RemoteSign(ctx, signRequest(key, object), object, true)
	if err != nil {
		t.Fatalf("remote sign under the promise: %v", err)
	}

	if len(resp.GetSignature()) == 0 {
		t.Fatal("the promise placed on desk-b did not cover the next commit")
	}

	screen.mu.Lock()
	asked = screen.asked
	screen.mu.Unlock()

	if asked != 1 {
		t.Errorf("the phone was asked about a commit the promise covered")
	}
}

// A push about a request names it the same way from the machine it started on
// and from a machine passing it on, so the phone alerts once (decision BY).
func TestAPushThreadIsTheRequestsWhereverItIsParked(t *testing.T) {
	own := &ladulasv1.ApprovalRequest{
		RequestId: "req",
		Requester: &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio"},
	}

	passed := &ladulasv1.ApprovalRequest{
		RequestId: "req",
		Requester: &ladulasv1.RequesterInfo{InstanceId: "SHA256:guppy"},
		Relay:     &ladulasv1.Relay{Origin: &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio"}},
	}

	other := &ladulasv1.ApprovalRequest{
		RequestId: "another",
		Requester: &ladulasv1.RequesterInfo{InstanceId: "SHA256:horatio"},
	}

	if wakeThread(own) != wakeThread(passed) {
		t.Error("one request is two threads depending on which machine parked it")
	}

	if wakeThread(own) == wakeThread(other) {
		t.Error("two requests share a thread, and the second would not alert")
	}
}
