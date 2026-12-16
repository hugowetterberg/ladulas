package keystore

import (
	"errors"
	"sort"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// The introducer's ledger and the recipient's memory of declines (decision
// CF). Both live in the encrypted document for the reason the outbox does:
// who is being introduced to whom, and who said no, is the map of who trusts
// whom.

// MaxIntroductions bounds the ledger. A mesh of n machines has n(n-1)/2 pairs;
// 256 is a mesh of twenty-three, more than anybody's household.
const MaxIntroductions = 256

// MaxDeclinedIntroductions bounds the remembered declines.
const MaxDeclinedIntroductions = 256

// IntroductionMemory is how long a decline is remembered, here and in a
// closed ledger entry.
const IntroductionMemory = 30 * 24 * time.Hour

// Introductions returns the ledger, oldest first.
func (v *Vault) Introductions() []*storepb.IntroductionEntry {
	v.mu.RLock()
	defer v.mu.RUnlock()

	out := make([]*storepb.IntroductionEntry, 0, len(v.doc.GetIntroductions()))
	for _, entry := range v.doc.GetIntroductions() {
		out = append(out, proto.CloneOf(entry))
	}

	sort.SliceStable(out, func(i, j int) bool {
		return out[i].GetOpenedAt().AsTime().Before(out[j].GetOpenedAt().AsTime())
	})

	return out
}

// PutIntroduction writes a ledger entry, replacing the one with the same
// session.
func (v *Vault) PutIntroduction(entry *storepb.IntroductionEntry) error {
	if entry.GetSessionId() == "" || len(entry.GetSides()) != 2 {
		return errors.New("keystore: an introduction needs a session and two sides")
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	kept := make([]*storepb.IntroductionEntry, 0, len(v.doc.GetIntroductions())+1)

	for _, existing := range v.doc.GetIntroductions() {
		if existing.GetSessionId() != entry.GetSessionId() {
			kept = append(kept, existing)
		}
	}

	kept = append(kept, proto.CloneOf(entry))

	v.doc.Introductions = boundIntroductions(kept)

	return v.save()
}

// RemoveIntroduction forgets a ledger entry.
func (v *Vault) RemoveIntroduction(session string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	kept := make([]*storepb.IntroductionEntry, 0, len(v.doc.GetIntroductions()))

	for _, existing := range v.doc.GetIntroductions() {
		if existing.GetSessionId() != session {
			kept = append(kept, existing)
		}
	}

	if len(kept) == len(v.doc.GetIntroductions()) {
		return nil
	}

	v.doc.Introductions = kept

	return v.save()
}

// boundIntroductions evicts once the ledger is full: closed entries before
// open ones, and among closed ones those whose close lapses (expiry, one-sided,
// deferral, revocation) before a decline, which is what keeps a "no" standing.
func boundIntroductions(entries []*storepb.IntroductionEntry) []*storepb.IntroductionEntry {
	if len(entries) <= MaxIntroductions {
		return entries
	}

	ordered := make([]*storepb.IntroductionEntry, len(entries))
	copy(ordered, entries)

	sort.SliceStable(ordered, func(i, j int) bool {
		wi, wj := introductionWeight(ordered[i]), introductionWeight(ordered[j])
		if wi != wj {
			return wi > wj
		}

		return ordered[i].GetOpenedAt().AsTime().After(ordered[j].GetOpenedAt().AsTime())
	})

	return ordered[:MaxIntroductions]
}

func introductionWeight(entry *storepb.IntroductionEntry) int {
	switch {
	case entry.GetClosedAt() == nil:
		return 3
	case entry.GetClose() == storepb.IntroductionClose_INTRODUCTION_CLOSE_DECLINED:
		return 2
	case entry.GetClose() == storepb.IntroductionClose_INTRODUCTION_CLOSE_PAIRED:
		return 1
	}

	return 0
}

// DeclinedIntroductions returns the declines still remembered.
func (v *Vault) DeclinedIntroductions() []*storepb.DeclinedIntroduction {
	v.mu.RLock()
	defer v.mu.RUnlock()

	cutoff := time.Now().Add(-IntroductionMemory)

	out := make([]*storepb.DeclinedIntroduction, 0, len(v.doc.GetDeclinedIntroductions()))

	for _, declined := range v.doc.GetDeclinedIntroductions() {
		if declined.GetAt().AsTime().Before(cutoff) {
			continue
		}

		out = append(out, proto.CloneOf(declined))
	}

	return out
}

// PutDeclinedIntroduction remembers a decline, replacing what was remembered
// about the same subject.
func (v *Vault) PutDeclinedIntroduction(declined *storepb.DeclinedIntroduction) error {
	if declined.GetSubject() == "" {
		return errors.New("keystore: a declined introduction needs a subject")
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	cutoff := time.Now().Add(-IntroductionMemory)

	kept := make([]*storepb.DeclinedIntroduction, 0, len(v.doc.GetDeclinedIntroductions())+1)

	for _, existing := range v.doc.GetDeclinedIntroductions() {
		if existing.GetSubject() == declined.GetSubject() ||
			existing.GetAt().AsTime().Before(cutoff) {
			continue
		}

		kept = append(kept, existing)
	}

	stored := proto.CloneOf(declined)
	if stored.GetAt() == nil {
		stored.At = timestamppb.Now()
	}

	kept = append(kept, stored)

	if len(kept) > MaxDeclinedIntroductions {
		sort.SliceStable(kept, func(i, j int) bool {
			return kept[i].GetAt().AsTime().Before(kept[j].GetAt().AsTime())
		})

		kept = kept[len(kept)-MaxDeclinedIntroductions:]
	}

	v.doc.DeclinedIntroductions = kept

	return v.save()
}

// ForgetDeclinedIntroduction drops the memory of a decline, which a pairing
// with the subject completing here is the person deciding to undo.
func (v *Vault) ForgetDeclinedIntroduction(subject string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	kept := make([]*storepb.DeclinedIntroduction, 0, len(v.doc.GetDeclinedIntroductions()))

	for _, existing := range v.doc.GetDeclinedIntroductions() {
		if existing.GetSubject() != subject {
			kept = append(kept, existing)
		}
	}

	if len(kept) == len(v.doc.GetDeclinedIntroductions()) {
		return nil
	}

	v.doc.DeclinedIntroductions = kept

	return v.save()
}

// QueueIntroductionNotice queues an introduction or a settlement, replacing
// one already queued for the same recipient, kind and session rather than
// adding a second. The replaced notice keeps its id, so that a result for it
// arriving a round late still finds what it was about.
func (v *Vault) QueueIntroductionNotice(queued *storepb.QueuedNotice) error {
	kind, session := NoticeSession(queued.GetNotice())
	if queued.GetRecipient() == "" || queued.GetNotice().GetId() == "" || session == "" {
		return errors.New("keystore: an introduction notice needs a recipient, an id and a session")
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	outbox := v.doc.GetNoticeOutbox()

	for i, existing := range outbox {
		k, s := NoticeSession(existing.GetNotice())
		if existing.GetRecipient() != queued.GetRecipient() || k != kind || s != session {
			continue
		}

		replaced := proto.CloneOf(queued)
		replaced.Notice.Id = existing.GetNotice().GetId()
		replaced.QueuedAt = existing.GetQueuedAt()
		outbox[i] = replaced

		v.doc.NoticeOutbox = outbox

		return v.save()
	}

	stored := proto.CloneOf(queued)
	if stored.GetQueuedAt() == nil {
		stored.QueuedAt = timestamppb.Now()
	}

	v.doc.NoticeOutbox = boundOutbox(append(outbox, stored))

	return v.save()
}

// DropSessionNotices forgets every notice queued about an introduction's
// session, which a new generation of it, or its end, makes stale.
func (v *Vault) DropSessionNotices(session string) (int, error) {
	return v.dropNoticesWhere(func(q *storepb.QueuedNotice) bool {
		_, s := NoticeSession(q.GetNotice())

		return s != "" && s == session
	})
}

// QueuedNotice finds a queued notice by recipient and id.
func (v *Vault) QueuedNotice(recipient, id string) (*storepb.QueuedNotice, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	for _, q := range v.doc.GetNoticeOutbox() {
		if q.GetRecipient() == recipient && q.GetNotice().GetId() == id {
			return proto.CloneOf(q), true
		}
	}

	return nil, false
}

// NoticeKind is what a notice is about, for the outbox's replacing and
// eviction.
type NoticeKind int

const (
	// NoticeOther is a revocation, or anything not about an introduction.
	NoticeOther NoticeKind = iota
	// NoticeIntroduction is one half of an introduction.
	NoticeIntroduction
	// NoticeSettled is an introducer's word on the other side.
	NoticeSettled
)

// NoticeSession says what kind of introduction traffic a notice is, and its
// session; NoticeOther and "" for anything else.
func NoticeSession(notice *ladulasv1.Notice) (NoticeKind, string) {
	switch body := notice.GetBody().(type) {
	case *ladulasv1.Notice_Introduction:
		return NoticeIntroduction, body.Introduction.GetSessionId()
	case *ladulasv1.Notice_Settled:
		return NoticeSettled, body.Settled.GetSessionId()
	}

	return NoticeOther, ""
}

// boundOutbox evicts once the outbox is full: introduction traffic, oldest
// first, before any revocation, because a lost introduction is sent again from
// the ledger and a lost revocation is lost.
func boundOutbox(outbox []*storepb.QueuedNotice) []*storepb.QueuedNotice {
	if len(outbox) <= MaxQueuedNotices {
		return outbox
	}

	ordered := make([]*storepb.QueuedNotice, len(outbox))
	copy(ordered, outbox)

	sort.SliceStable(ordered, func(i, j int) bool {
		ki, _ := NoticeSession(ordered[i].GetNotice())
		kj, _ := NoticeSession(ordered[j].GetNotice())

		if (ki == NoticeOther) != (kj == NoticeOther) {
			return ki != NoticeOther
		}

		return ordered[i].GetQueuedAt().AsTime().Before(ordered[j].GetQueuedAt().AsTime())
	})

	return ordered[len(ordered)-MaxQueuedNotices:]
}
