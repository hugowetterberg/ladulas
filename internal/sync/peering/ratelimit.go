package peering

import (
	"sync"
	"time"
)

// RateLimit is a token bucket: Burst requests at once, refilled at one
// request per Every.
type RateLimit struct {
	Every time.Duration
	Burst int
}

// Default pairing limits. An unknown machine can make a certificate for
// free, so requests are limited per source address and in total.
var (
	DefaultPairingLimitPerSource = RateLimit{Every: 10 * time.Second, Burst: 5}
	DefaultPairingLimitTotal     = RateLimit{Every: 2 * time.Second, Burst: 20}
)

type bucket struct {
	tokens float64
	last   time.Time
}

func (b *bucket) take(l RateLimit, now time.Time) bool {
	if l.Every <= 0 {
		return true
	}

	if b.last.IsZero() {
		b.tokens = float64(l.Burst)
	} else {
		b.tokens += float64(now.Sub(b.last)) / float64(l.Every)
		b.tokens = min(b.tokens, float64(l.Burst))
	}

	b.last = now

	if b.tokens < 1 {
		return false
	}

	b.tokens--

	return true
}

// maxSources bounds the per-source buckets kept; full buckets are dropped
// first, and when that isn't enough, all of them.
const maxSources = 4096

type limiter struct {
	perSource RateLimit
	total     RateLimit

	mu      sync.Mutex
	all     bucket
	sources map[string]*bucket
}

func newLimiter(perSource, total RateLimit) *limiter {
	return &limiter{
		perSource: perSource,
		total:     total,
		sources:   make(map[string]*bucket),
	}
}

// allow takes a token for source, and from the total.
func (l *limiter) allow(source string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.sources[source]
	if !ok {
		if len(l.sources) >= maxSources {
			l.prune(now)
		}

		b = &bucket{}
		l.sources[source] = b
	}

	if !b.take(l.perSource, now) {
		return false
	}

	return l.all.take(l.total, now)
}

func (l *limiter) prune(now time.Time) {
	full := time.Duration(l.perSource.Burst) * l.perSource.Every

	for k, b := range l.sources {
		if now.Sub(b.last) >= full {
			delete(l.sources, k)
		}
	}

	if len(l.sources) >= maxSources {
		clear(l.sources)
	}
}
