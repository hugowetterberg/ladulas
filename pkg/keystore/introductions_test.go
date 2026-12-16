package keystore_test

import (
	"fmt"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/keystore"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

func introductionNotice(recipient, id, session string) *storepb.QueuedNotice {
	return &storepb.QueuedNotice{
		Recipient: recipient,
		Notice: &ladulasv1.Notice{
			Id: id,
			Body: &ladulasv1.Notice_Introduction{
				Introduction: &ladulasv1.Introduction{SessionId: session, Name: id},
			},
		},
	}
}

// One queued introduction per recipient and session: queuing it again
// replaces it and keeps the first one's id, so a result a round late still
// finds it.
func TestAnIntroductionIsQueuedOncePerSession(t *testing.T) {
	vault, _ := newVault(t)

	if err := vault.QueueIntroductionNotice(introductionNotice("phone", "first", "s1")); err != nil {
		t.Fatalf("queue: %v", err)
	}

	if err := vault.QueueIntroductionNotice(introductionNotice("phone", "second", "s1")); err != nil {
		t.Fatalf("queue again: %v", err)
	}

	queued := vault.QueuedNotices("phone")
	if len(queued) != 1 {
		t.Fatalf("%d notices queued, want one", len(queued))
	}

	if queued[0].GetNotice().GetId() != "first" ||
		queued[0].GetNotice().GetIntroduction().GetName() != "second" {
		t.Errorf("queued %v, want the second body under the first id", queued[0].GetNotice())
	}

	if _, ok := vault.QueuedNotice("phone", "first"); !ok {
		t.Error("the notice is not found by its id")
	}

	if dropped, err := vault.DropSessionNotices("s1"); err != nil || dropped != 1 {
		t.Errorf("dropped %d (%v), want one", dropped, err)
	}
}

// A full outbox gives up introduction traffic before a revocation: a lost
// introduction is sent again from the ledger, a lost revocation is lost.
func TestAFullOutboxKeepsRevocations(t *testing.T) {
	vault, _ := newVault(t)

	old := timestamppb.New(time.Now().Add(-time.Hour))

	err := vault.QueueNotices([]*storepb.QueuedNotice{{
		Recipient: "desk",
		QueuedAt:  old,
		Notice: &ladulasv1.Notice{
			Id: "revocation",
			Body: &ladulasv1.Notice_Revocation{
				Revocation: &ladulasv1.Revocation{Fingerprint: "SHA256:gone"},
			},
		},
	}})
	if err != nil {
		t.Fatalf("queue the revocation: %v", err)
	}

	for i := range keystore.MaxQueuedNotices {
		err := vault.QueueIntroductionNotice(
			introductionNotice("desk", fmt.Sprintf("n%d", i), fmt.Sprintf("s%d", i)))
		if err != nil {
			t.Fatalf("queue: %v", err)
		}
	}

	if _, ok := vault.QueuedNotice("desk", "revocation"); !ok {
		t.Error("the revocation was evicted for introduction traffic")
	}

	if got := len(vault.QueuedNotices("")); got != keystore.MaxQueuedNotices {
		t.Errorf("%d queued, want %d", got, keystore.MaxQueuedNotices)
	}
}

// A decline is remembered by subject, replaced by a newer one, and forgotten
// on request.
func TestADeclineIsRememberedBySubject(t *testing.T) {
	vault, _ := newVault(t)

	for _, reason := range []string{"first", "second"} {
		err := vault.PutDeclinedIntroduction(&storepb.DeclinedIntroduction{
			Subject: "SHA256:q",
			Answer:  ladulasv1.PairingAnswer_PAIRING_ANSWER_DECLINED,
			Reason:  reason,
		})
		if err != nil {
			t.Fatalf("remember: %v", err)
		}
	}

	declined := vault.DeclinedIntroductions()
	if len(declined) != 1 || declined[0].GetReason() != "second" {
		t.Fatalf("remembered %v", declined)
	}

	err := vault.PutDeclinedIntroduction(&storepb.DeclinedIntroduction{
		Subject: "SHA256:old",
		At:      timestamppb.New(time.Now().Add(-keystore.IntroductionMemory - time.Hour)),
	})
	if err != nil {
		t.Fatalf("remember an old one: %v", err)
	}

	if got := len(vault.DeclinedIntroductions()); got != 1 {
		t.Errorf("%d declines remembered, want the old one forgotten", got)
	}

	if err := vault.ForgetDeclinedIntroduction("SHA256:q"); err != nil {
		t.Fatalf("forget: %v", err)
	}

	if got := len(vault.DeclinedIntroductions()); got != 0 {
		t.Errorf("%d declines remembered after forgetting", got)
	}
}

// The ledger keeps one entry per session and evicts closed entries before
// open ones, and a decline last of the closed.
func TestTheLedgerEvictsWhatLapsesFirst(t *testing.T) {
	vault, _ := newVault(t)

	sides := func() []*storepb.IntroductionSide {
		return []*storepb.IntroductionSide{{Fingerprint: "a"}, {Fingerprint: "b"}}
	}

	put := func(session string, closed storepb.IntroductionClose) {
		t.Helper()

		entry := &storepb.IntroductionEntry{
			SessionId: session,
			OpenedAt:  timestamppb.Now(),
			Sides:     sides(),
		}

		if closed != storepb.IntroductionClose_INTRODUCTION_CLOSE_UNSPECIFIED {
			entry.Close = closed
			entry.ClosedAt = timestamppb.Now()
		}

		if err := vault.PutIntroduction(entry); err != nil {
			t.Fatalf("put %s: %v", session, err)
		}
	}

	put("declined", storepb.IntroductionClose_INTRODUCTION_CLOSE_DECLINED)
	put("expired", storepb.IntroductionClose_INTRODUCTION_CLOSE_EXPIRED)

	for i := range keystore.MaxIntroductions - 1 {
		put(fmt.Sprintf("open%d", i), storepb.IntroductionClose_INTRODUCTION_CLOSE_UNSPECIFIED)
	}

	seen := map[string]bool{}
	for _, entry := range vault.Introductions() {
		seen[entry.GetSessionId()] = true
	}

	if seen["expired"] || !seen["declined"] {
		t.Errorf("kept expired %v and declined %v; want the decline kept",
			seen["expired"], seen["declined"])
	}

	if err := vault.RemoveIntroduction("declined"); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if len(vault.Introductions()) != keystore.MaxIntroductions-1 {
		t.Errorf("%d entries after removing one", len(vault.Introductions()))
	}
}
