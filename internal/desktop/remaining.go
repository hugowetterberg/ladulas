package desktop

import (
	"strconv"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// Home's words for time (decision CC): how long a promise has left, and how
// long ago something happened. Both are read at a glance, beside a bar or a
// face, so they say the two largest units and nothing finer: "1h 5m
// remaining" rather than "Mon, 14 Dec 2026 18:05:00 CET", which was the
// string the grant rows showed and which made the reader do the subtraction.

// Remaining is how long a promise has left, as a grant card says it: "3d 4h
// remaining", "1h 5m remaining", "42m remaining", "Under a minute
// remaining", and "Expired" once it has run out and the poll has not yet
// taken the card away.
func Remaining(left time.Duration) string {
	if left <= 0 {
		return "Expired"
	}

	if left < time.Minute {
		return "Under a minute remaining"
	}

	minutes := int64(left / time.Minute)
	days, hours, mins := minutes/(24*60), minutes/60%24, minutes%60

	switch {
	case days > 0:
		return strconv.FormatInt(days, 10) + "d " + strconv.FormatInt(hours, 10) + "h remaining"
	case hours > 0:
		return strconv.FormatInt(hours, 10) + "h " + strconv.FormatInt(mins, 10) + "m remaining"
	default:
		return strconv.FormatInt(mins, 10) + "m remaining"
	}
}

// RemainingSoon is how close to its end a promise is before its card says so
// in amber: close enough that somebody relying on it should extend it now.
const RemainingSoon = 10 * time.Minute

// Left is the share of a promise still to run, from 0 to 1, for the bar
// under its time. A promise with no known start has the whole bar until it
// ends: a bar that guessed would be a number nobody can check.
func Left(created, expires, now time.Time) float64 {
	if !now.Before(expires) {
		return 0
	}

	total := expires.Sub(created)
	if created.IsZero() || total <= 0 {
		return 1
	}

	return min(1, float64(expires.Sub(now))/float64(total))
}

// Ago is how long ago something happened, as the activity feed says it:
// "now", "42 s", "5 min", "3 h", "2 d".
func Ago(since time.Duration) string {
	switch {
	case since < 10*time.Second:
		return "now"
	case since < time.Minute:
		return strconv.FormatInt(int64(since/time.Second), 10) + " s"
	case since < time.Hour:
		return strconv.FormatInt(int64(since/time.Minute), 10) + " min"
	case since < 24*time.Hour:
		return strconv.FormatInt(int64(since/time.Hour), 10) + " h"
	default:
		return strconv.FormatInt(int64(since/(24*time.Hour)), 10) + " d"
	}
}

// Ended is how a promise that has stopped answering says so on its card
// (decision CD): "Expired just now", "Expired 20 min ago", "Revoked 3 h ago".
func Ended(revoked bool, since time.Duration) string {
	verb := "Expired"
	if revoked {
		verb = "Revoked"
	}

	if since < 10*time.Second {
		return verb + " just now"
	}

	return verb + " " + Ago(since) + " ago"
}

// Home's other words.
const (
	// HomeSyncLink is the link beside sync's time to reconcile.
	HomeSyncLink = "Sync status ›"
	// HomeFeedEmpty is the activity feed with nothing in it.
	HomeFeedEmpty = "Nothing has been decided yet. Requests answered here " +
		"or by a paired machine show up as they happen."
	// HomeAllActivity is the link from the feed to the Activity page.
	HomeAllActivity = "All activity ›"
)

// OutcomeWords is a decision's outcome as a feed row says it, under its
// title: "Approved", "Approved for 1 hour", "Denied".
func OutcomeWords(outcome string) string {
	if outcome == "" {
		return ""
	}

	return strings.ToUpper(outcome[:1]) + outcome[1:]
}

// Denied says an outcome was a refusal or a failure, which the feed draws in
// red.
func Denied(outcome string) bool {
	return outcome == "denied" || outcome == "failed"
}

// Approved says an outcome let the request through, which the feed draws in
// green: "approved", or "approved for" a while. What is neither, a request
// that timed out or had nobody to ask, is drawn as a warning.
func Approved(outcome string) bool {
	return strings.HasPrefix(outcome, "approved")
}

// Home's headings.
const (
	HomeWaitingHeading  = "Waiting for you"
	HomeMachinesHeading = "Machines"
	HomeGrantsHeading   = "Grants"
	// HomeEndedHeading heads the grants that ended in the last day, under
	// the live ones (decision CD).
	HomeEndedHeading    = "Ended in the last day"
	HomeActivityHeading = "Recent activity"
	// AddMachine is the last machine tile, and the sidebar's entry.
	AddMachine = "Add a machine"
	// RevokePendingWords stands in a grant card's time while a revoke has
	// not reached the machine holding it.
	RevokePendingWords = "Revoke pending"
)

// HomeMachinesCount is what the Machines heading says beside it: "4 paired ·
// 2 in contact".
func HomeMachinesCount(paired, reached int) string {
	return strconv.Itoa(paired) + " paired · " + strconv.Itoa(reached) + " in contact"
}

// UseCount is how often a promise has been used, as its card says it.
func UseCount(n int) string {
	if n == 1 {
		return "1 use"
	}

	return strconv.Itoa(n) + " uses"
}

// GrantWhere is a grant card's second line: who the promise is for, and
// where it is kept. A promise handed over is the holder's to keep ("Held on
// lazlo"); one kept here names the machine it was made for when that is
// known ("For guppy · kept here").
func GrantWhere(grant bridge.GrantSummaryView, forName string) string {
	if grant.Delegated {
		return "Held on " + grant.Delegate
	}

	if forName != "" {
		return "For " + forName + " · kept here"
	}

	return "Kept here"
}

// GrantEnds is when a promise ends, to the minute, which the card leaves
// to its sheet now that it says how long is left.
func GrantEnds(grant bridge.GrantSummaryView) string {
	if ended, err := time.Parse(time.RFC3339, grant.EndedAt); err == nil {
		at := ended.Local().Format(time.RFC1123)

		if grant.Revoked {
			return "Revoked " + at + ". It would have run until " + grant.Expires + "."
		}

		return "Ran out " + at + "."
	}

	if grant.RevokePending {
		return "Revoked here, and still kept until " + grant.Expires + " by the machine holding it."
	}

	return "Ends " + grant.Expires + "."
}
