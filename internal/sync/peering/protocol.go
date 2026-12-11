package peering

import (
	"fmt"
	"strconv"

	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
)

// Peer protocol versions this build speaks. Peers use the highest version
// both speak; protobuf changes stay additive within the range.
//
//   - 1: Hello. (Pairing was psync's own until decision BI; it is
//     Ladulås's now, and version 1 is Hello alone.)
//   - 2: SyncService, the file sync stream.
//   - 3: GitService, git-aware sync; file sync carries a repository's
//     config, hooks and info, and deletes projects as a whole.
//   - 4: the forwarded admin service (internal/remoteadmin), which carries
//     local API calls; within version 4 they change only additively, as
//     the local API's ladulas.sync.local.v1 does.
const (
	ProtocolMin uint32 = 1
	ProtocolMax uint32 = 4
)

// DefaultProtocols is the range this build speaks.
var DefaultProtocols = ProtocolRange{Min: ProtocolMin, Max: ProtocolMax}

// ProtocolRange is an inclusive range of protocol versions.
type ProtocolRange struct {
	Min uint32
	Max uint32
}

// Known reports whether the range was announced at all.
func (r ProtocolRange) Known() bool {
	return r.Max != 0
}

// Valid reports whether the range is well formed.
func (r ProtocolRange) Valid() bool {
	return r.Min >= 1 && r.Min <= r.Max
}

func (r ProtocolRange) String() string {
	if r.Min == r.Max {
		return strconv.FormatUint(uint64(r.Min), 10)
	}

	return fmt.Sprintf("%d-%d", r.Min, r.Max)
}

func (r ProtocolRange) proto() *peerv1.ProtocolRange {
	return &peerv1.ProtocolRange{Min: r.Min, Max: r.Max}
}

func rangeFromProto(p *peerv1.ProtocolRange) ProtocolRange {
	r := ProtocolRange{Min: p.GetMin(), Max: p.GetMax()}
	if !r.Valid() {
		return ProtocolRange{}
	}

	return r
}

// Negotiate returns the highest version in both ranges, or 0 when they do
// not overlap.
func Negotiate(a, b ProtocolRange) uint32 {
	if !a.Valid() || !b.Valid() {
		return 0
	}

	hi := min(a.Max, b.Max)
	lo := max(a.Min, b.Min)

	if hi < lo {
		return 0
	}

	return hi
}
