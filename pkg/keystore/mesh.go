package keystore

import (
	"errors"
	"sort"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/hugowetterberg/ladulas/pkg/storepb"
)

// The mesh's state (decision BV): the notices this instance owes paired
// machines, and the machines it has revoked. Both live in the encrypted
// document beside the trust records, because both are about who this machine
// trusts: an introduction waiting for a phone names a machine, and the list of
// revoked machines is the list an attacker with the disk would most like to
// read.

// MaxQueuedNotices bounds the outbox. A mesh of a dozen machines meshed twice
// over is a few hundred notices at the very most; the bound is what stops a
// recipient that never collects from growing the store for ever. The oldest
// go first.
const MaxQueuedNotices = 512

// MaxRevokedPeers bounds the remembered revocations. The oldest go first, and
// a forgotten one costs only that a stale introduction asks a person again.
const MaxRevokedPeers = 128

// QueueNotices adds notices to the outbox.
func (v *Vault) QueueNotices(queued []*storepb.QueuedNotice) error {
	for _, q := range queued {
		if q.GetRecipient() == "" || q.GetNotice().GetId() == "" {
			return errors.New("keystore: a queued notice needs a recipient and an id")
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	outbox := v.doc.GetNoticeOutbox()

	for _, q := range queued {
		stored := proto.CloneOf(q)
		if stored.GetQueuedAt() == nil {
			stored.QueuedAt = timestamppb.Now()
		}

		outbox = append(outbox, stored)
	}

	if len(outbox) > MaxQueuedNotices {
		sort.SliceStable(outbox, func(i, j int) bool {
			return outbox[i].GetQueuedAt().AsTime().Before(outbox[j].GetQueuedAt().AsTime())
		})

		outbox = outbox[len(outbox)-MaxQueuedNotices:]
	}

	v.doc.NoticeOutbox = outbox

	return v.save()
}

// QueuedNotices returns what is waiting for one recipient, oldest first, or
// for every recipient when the fingerprint is empty.
func (v *Vault) QueuedNotices(recipient string) []*storepb.QueuedNotice {
	v.mu.RLock()
	defer v.mu.RUnlock()

	var out []*storepb.QueuedNotice

	for _, q := range v.doc.GetNoticeOutbox() {
		if recipient == "" || q.GetRecipient() == recipient {
			out = append(out, proto.CloneOf(q))
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		return out[i].GetQueuedAt().AsTime().Before(out[j].GetQueuedAt().AsTime())
	})

	return out
}

// DropNotices forgets the named notices for one recipient, which is what an
// answer from it means, and returns how many went.
func (v *Vault) DropNotices(recipient string, ids []string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}

	drop := make(map[string]bool, len(ids))
	for _, id := range ids {
		drop[id] = true
	}

	return v.dropNoticesWhere(func(q *storepb.QueuedNotice) bool {
		return q.GetRecipient() == recipient && drop[q.GetNotice().GetId()]
	})
}

// DropNoticesFor forgets everything queued for a recipient, which is what
// revoking it means: nothing is owed a machine this one no longer trusts.
func (v *Vault) DropNoticesFor(recipient string) (int, error) {
	return v.dropNoticesWhere(func(q *storepb.QueuedNotice) bool {
		return q.GetRecipient() == recipient
	})
}

func (v *Vault) dropNoticesWhere(drop func(*storepb.QueuedNotice) bool) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	kept := make([]*storepb.QueuedNotice, 0, len(v.doc.GetNoticeOutbox()))
	dropped := 0

	for _, q := range v.doc.GetNoticeOutbox() {
		if drop(q) {
			dropped++

			continue
		}

		kept = append(kept, q)
	}

	if dropped == 0 {
		return 0, nil
	}

	v.doc.NoticeOutbox = kept

	return dropped, v.save()
}

// NoteRevoked remembers that a machine was revoked, replacing what was
// remembered about it before.
func (v *Vault) NoteRevoked(revoked *storepb.RevokedPeer) error {
	if revoked.GetFingerprint() == "" {
		return errors.New("keystore: a revoked peer needs a fingerprint")
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	kept := make([]*storepb.RevokedPeer, 0, len(v.doc.GetRevokedPeers())+1)

	for _, existing := range v.doc.GetRevokedPeers() {
		if existing.GetFingerprint() != revoked.GetFingerprint() {
			kept = append(kept, existing)
		}
	}

	stored := proto.CloneOf(revoked)
	if stored.GetRevokedAt() == nil {
		stored.RevokedAt = timestamppb.Now()
	}

	kept = append(kept, stored)

	if len(kept) > MaxRevokedPeers {
		sort.SliceStable(kept, func(i, j int) bool {
			return kept[i].GetRevokedAt().AsTime().Before(kept[j].GetRevokedAt().AsTime())
		})

		kept = kept[len(kept)-MaxRevokedPeers:]
	}

	v.doc.RevokedPeers = kept

	return v.save()
}

// Revoked says when a machine was revoked here, if it was.
func (v *Vault) Revoked(fingerprint string) (time.Time, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()

	for _, revoked := range v.doc.GetRevokedPeers() {
		if revoked.GetFingerprint() == fingerprint {
			return revoked.GetRevokedAt().AsTime(), true
		}
	}

	return time.Time{}, false
}

// ForgetRevoked drops the memory of a revocation, which a fresh pairing with
// that machine is the person here deciding to undo.
func (v *Vault) ForgetRevoked(fingerprint string) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	kept := make([]*storepb.RevokedPeer, 0, len(v.doc.GetRevokedPeers()))

	for _, revoked := range v.doc.GetRevokedPeers() {
		if revoked.GetFingerprint() != fingerprint {
			kept = append(kept, revoked)
		}
	}

	if len(kept) == len(v.doc.GetRevokedPeers()) {
		return nil
	}

	v.doc.RevokedPeers = kept

	return v.save()
}
