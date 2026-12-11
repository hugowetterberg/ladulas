package filesync

import (
	"context"
	"fmt"
	"time"

	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
)

// The time to reconcile is how long a change takes to be in place on the
// other machine: from when the machine that made it noticed it, its
// entry's index time, to when the other machine acknowledged having
// applied it, both on the clock of the machine that made it. That machine
// times its own changes ('out'), and reports the times to the peer, which
// keeps them as how long its peers' changes take to reach it ('in'). A
// sample stands for the changes one acknowledgement covered in one
// project, with their mean. Only changes actually sent are counted. More
// than reconcileMaxRange changes acknowledged at once, as after a first
// scan, says nothing about how quickly changes reconcile and is left out,
// and so is a change that waited longer than reconcileWindow for a peer
// that was away.
const (
	reconcileWindow   = time.Hour
	reconcileMaxRange = 2000
	// reconcileMaxLatency bounds what is believed of a sample: a change
	// is only timed when it was indexed within reconcileWindow of being
	// sent, so anything much longer is a peer's arithmetic, not a wait.
	// Builds before 2026-12-11 summed index times as nanoseconds since
	// the epoch, which overflows at six changes and reported latencies
	// of about 97 years; those are refused when they arrive and skipped
	// where they were stored.
	reconcileMaxLatency = 24 * time.Hour
)

type reconcileSample struct {
	at      time.Time
	project int64
	peer    string
	in      bool
	changes int64
	latency time.Duration
}

// sentChanges is this machine's own changes in one IndexUpdate: how many,
// and their index times. Only what was sent is counted, so what the
// update's range covers without sending it, such as the inside of a
// repository or a large file waiting for its approval, is not.
type sentChanges struct {
	upTo    int64
	changes int64
	// base is the earliest index time a counted change may have, and
	// offsetSum the sum of each one's index time less base. Summing the
	// index times themselves overflows int64 at six changes, since each
	// is about 1.8e18 nanoseconds since the epoch; an offset is under
	// reconcileWindow.
	base      int64
	offsetSum int64
}

// noteReconciled times this machine's changes in the IndexUpdates of a
// project the session's peer has now acknowledged applying, up to
// sequence number applied, and tells the peer. Only updates sent on this
// stream are timed.
func (s *session) noteReconciled(ref projectRef, applied int64) error {
	e := s.e

	s.mu.Lock()

	now := time.Now()

	// waited is the sum of the changes' latencies: per update, its
	// changes times how long ago its base was, less their offsets.
	var n, waited int64

	timed := s.timed[ref.Project.ID]
	for len(timed) > 0 && timed[0].upTo <= applied {
		n += timed[0].changes
		waited += timed[0].changes*(now.UnixNano()-timed[0].base) - timed[0].offsetSum
		timed = timed[1:]
	}

	s.timed[ref.Project.ID] = timed
	s.mu.Unlock()

	if n == 0 || n > reconcileMaxRange {
		return nil
	}

	mean := time.Duration(waited / n)
	if mean < 0 || mean > reconcileMaxLatency {
		return nil
	}

	e.xfers.note(reconcileSample{
		at: now, project: ref.Project.ID, peer: s.peer, changes: n, latency: mean,
	})

	// Best effort: a report that does not fit the queue is dropped rather
	// than hold up the stream.
	select {
	case s.out <- &peerv1.SyncMessage{Message: &peerv1.SyncMessage_ReconcileReport{
		ReconcileReport: &peerv1.ReconcileReport{
			FolderId: ref.Folder.FolderID, Project: ref.Project.Name,
			Changes: n, MeanLatencyNs: mean.Nanoseconds(), AtNs: now.UnixNano(),
		},
	}}:
	default:
	}

	return nil
}

// onReconcileReport keeps what a peer reports of how long its changes
// took to reach this machine.
func (s *session) onReconcileReport(r *peerv1.ReconcileReport) error {
	ref, ok, err := s.e.lookup(s.ctx, r.GetFolderId(), r.GetProject())
	if err != nil || !ok || r.GetChanges() <= 0 || r.GetMeanLatencyNs() < 0 ||
		r.GetMeanLatencyNs() > reconcileMaxLatency.Nanoseconds() {
		return err
	}

	// On the peer's clock; one that runs ahead is not let place a sample
	// in this machine's future.
	at := time.Unix(0, r.GetAtNs())
	if now := time.Now(); at.After(now) {
		at = now
	}

	s.e.xfers.note(reconcileSample{
		at: at, project: ref.Project.ID, peer: s.peer, in: true, changes: r.GetChanges(),
		latency: time.Duration(r.GetMeanLatencyNs()),
	})

	return nil
}

// ReconcileStats is the time to reconcile: smoothed over the last minute,
// and per minute over the last hour for a sparkline.
type ReconcileStats struct {
	// Current is the mean over the last minute, and Samples how many it
	// is taken from; with none, Current is zero.
	Current time.Duration
	Samples int
	// Minutes are the means of the last 60 minutes, the current one last,
	// -1 for a minute without samples.
	Minutes []time.Duration
	// Last is when the latest sample of the hour was taken.
	Last time.Time
}

// Reconcile works out the time to reconcile in a parent folder or a
// project, or everywhere, one way or both; the query's times are not
// used. Means are weighted by the changes each sample stands for.
func (e *Engine) Reconcile(ctx context.Context, q ActivityQuery) (ReconcileStats, error) {
	const minutes = 60

	now := time.Now()
	end := now.Truncate(time.Minute).Add(time.Minute)

	q.From, q.To = end.Add(-minutes*time.Minute), end

	where, args := q.where()

	out := ReconcileStats{Minutes: make([]time.Duration, minutes)}
	for i := range out.Minutes {
		out.Minutes[i] = -1
	}

	//nolint:gosec // the conditions are fixed strings; the values are bound
	rows, err := e.opts.DB.QueryContext(ctx, `
SELECT (t.at_ns - ?) / ?, sum(t.latency_ns * t.changes), sum(t.changes), max(t.at_ns),
       sum(CASE WHEN t.at_ns >= ? THEN t.latency_ns * t.changes ELSE 0 END),
       sum(CASE WHEN t.at_ns >= ? THEN t.changes ELSE 0 END)
FROM reconcile_sample t INDEXED BY reconcile_sample_at
JOIN project p ON p.id = t.project
JOIN parent_folder f ON f.id = p.folder
WHERE t.latency_ns BETWEEN 0 AND ? AND `+where+`
GROUP BY 1`, append([]any{
		q.From.UnixNano(), time.Minute.Nanoseconds(),
		now.Add(-time.Minute).UnixNano(), now.Add(-time.Minute).UnixNano(),
		reconcileMaxLatency.Nanoseconds(),
	}, args...)...)
	if err != nil {
		return out, fmt.Errorf("sum reconcile samples: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var recent int64

	for rows.Next() {
		var i, sum, n, last, recentSum, recentN int64

		err := rows.Scan(&i, &sum, &n, &last, &recentSum, &recentN)
		if err != nil {
			return out, fmt.Errorf("read reconcile samples: %w", err)
		}

		if i >= 0 && i < minutes && n > 0 {
			out.Minutes[i] = time.Duration(sum / n)
		}

		if t := time.Unix(0, last); t.After(out.Last) {
			out.Last = t
		}

		recent += recentSum
		out.Samples += int(recentN)
	}

	err = rows.Err()
	if err != nil {
		return out, fmt.Errorf("read reconcile samples: %w", err)
	}

	if out.Samples > 0 {
		out.Current = time.Duration(recent / int64(out.Samples))
	}

	return out, nil
}
