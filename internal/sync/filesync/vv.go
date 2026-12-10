package filesync

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
)

// Version is a version vector: for every peer that has changed an entry,
// the counter of its latest change. A peer's counter is its local sequence
// number at the time of the change, so counters only ever grow, also
// across a tombstone that has been released in between.
type Version map[string]uint64

// Ordering is how two versions relate.
type Ordering int

const (
	// Equal versions are the same.
	Equal Ordering = iota
	// Newer means the first version has seen everything the second has,
	// and more.
	Newer
	// Older means the second version has seen everything the first has,
	// and more.
	Older
	// Concurrent versions each have a change the other has not seen.
	Concurrent
)

func (o Ordering) String() string {
	switch o {
	case Equal:
		return "equal"
	case Newer:
		return "newer"
	case Older:
		return "older"
	case Concurrent:
		return "concurrent"
	default:
		return "concurrent"
	}
}

// Compare relates v to o.
func (v Version) Compare(o Version) Ordering {
	var ahead, behind bool

	for id, n := range v {
		if n > o[id] {
			ahead = true
		}
	}

	for id, n := range o {
		if n > v[id] {
			behind = true
		}
	}

	switch {
	case ahead && behind:
		return Concurrent
	case ahead:
		return Newer
	case behind:
		return Older
	default:
		return Equal
	}
}

// Merge returns the version that has seen everything either has.
func (v Version) Merge(o Version) Version {
	out := make(Version, max(len(v), len(o)))

	maps.Copy(out, v)

	for id, n := range o {
		if n > out[id] {
			out[id] = n
		}
	}

	return out
}

// With returns a copy of v in which peer's counter is n.
func (v Version) With(peer string, n uint64) Version {
	out := make(Version, len(v)+1)

	maps.Copy(out, v)
	out[peer] = n

	return out
}

// Encode is the form a version is stored in.
func (v Version) Encode() string {
	if len(v) == 0 {
		return "{}"
	}

	// Marshalling a map of strings to integers cannot fail, and writes
	// the keys in sorted order.
	b, _ := json.Marshal(map[string]uint64(v))

	return string(b)
}

// DecodeVersion parses a stored version.
func DecodeVersion(s string) (Version, error) {
	v := Version{}

	if s == "" {
		return v, nil
	}

	err := json.Unmarshal([]byte(s), &v)
	if err != nil {
		return nil, fmt.Errorf("decode version %q: %w", s, err)
	}

	return v, nil
}

// counter turns an index sequence number into a version counter or a
// sequence number on the wire. Sequence numbers start at 1, so a negative
// one is a bug; it becomes 0 rather than wrapping to a huge counter.
func counter(seq int64) uint64 {
	if seq < 0 {
		return 0
	}

	return uint64(seq)
}

// localSeq turns a sequence number from the wire into an index one. One
// beyond what an int64 holds is clamped to the largest rather than
// wrapping negative, so that range checks on it still hold.
func localSeq(seq uint64) int64 {
	if seq > math.MaxInt64 {
		return math.MaxInt64
	}

	return int64(seq)
}
