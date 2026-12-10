package peering

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	peerv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1"
)

// Peer protocol versions this build speaks. Peers use the highest version
// both speak; protobuf changes stay additive within the range.
//
//   - 1: pairing and Hello.
//   - 2: SyncService, the file sync stream.
//   - 3: GitService, git-aware sync; file sync carries a repository's
//     config, hooks and info, and deletes projects as a whole.
//   - 4: the forwarded admin service (internal/remoteadmin), which carries
//     local API calls; within version 4 they change only additively, as
//     the local API's psync.local.v1 does.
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

// DefaultPort is the peer listener's port, used for an address given
// without one.
const DefaultPort = 8486

// ErrInvalidAddress is returned by NormalizeAddress.
var ErrInvalidAddress = errors.New("invalid peer address")

// maxAddressLength bounds an address a peer sends.
const maxAddressLength = 260

// NormalizeAddress turns a host, an IP, or host:port into host:port,
// adding DefaultPort when the port is missing. IPv6 literals may be given
// with or without brackets.
func NormalizeAddress(s string) (string, error) {
	s = strings.TrimSpace(s)

	if s == "" || len(s) > maxAddressLength {
		return "", fmt.Errorf("%w: %q", ErrInvalidAddress, s)
	}

	host, port, err := net.SplitHostPort(s)
	if err != nil {
		// No port: a bare host, a bare IPv6 literal, or [v6].
		host = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
		port = strconv.Itoa(DefaultPort)
	}

	if host == "" || strings.ContainsAny(host, "/ \t\x00[]@") {
		return "", fmt.Errorf("%w: %q", ErrInvalidAddress, s)
	}

	if strings.Contains(host, ":") {
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return "", fmt.Errorf("%w: %q", ErrInvalidAddress, s)
		}

		host = ip.String()
	}

	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return "", fmt.Errorf("%w: bad port in %q", ErrInvalidAddress, s)
	}

	return net.JoinHostPort(host, strconv.FormatUint(n, 10)), nil
}

// normalizeAll keeps the valid, distinct addresses of addrs, at most
// maxAddresses of them.
func normalizeAll(addrs []string) []string {
	var out []string

	for _, a := range addrs {
		n, err := NormalizeAddress(a)
		if err != nil {
			continue
		}

		if !contains(out, n) {
			out = append(out, n)
		}

		if len(out) >= maxAddresses {
			break
		}
	}

	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}

	return false
}

// ListenAddresses lists the addresses a listener bound to bound can be
// reached on from other machines. A listener on a specific IP is reachable
// on that IP. One on the unspecified address is reachable on every
// interface address except loopback and link-local ones, which another
// machine cannot use; interface addresses are read on every call, so an
// address that appears after startup (a Tailscale address, say) is
// announced too.
func ListenAddresses(bound net.Addr) []string {
	ap, err := netip.ParseAddrPort(bound.String())
	if err != nil {
		return nil
	}

	port := strconv.Itoa(int(ap.Port()))

	if !ap.Addr().IsUnspecified() {
		return []string{net.JoinHostPort(ap.Addr().Unmap().String(), port)}
	}

	ifaddrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}

	var out []string

	for _, a := range ifaddrs {
		prefix, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}

		ip := prefix.Addr().Unmap()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
			continue
		}

		if ap.Addr().Is4() && !ip.Is4() {
			continue
		}

		out = append(out, net.JoinHostPort(ip.String(), port))
	}

	return out
}

// observedAddress combines the IP a peer connected from with the port of
// the first address it announced, which is how a peer behind an address
// it does not know about itself can still be reached.
func observedAddress(remote string, announced []string) string {
	if len(announced) == 0 {
		return ""
	}

	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return ""
	}

	_, port, err := net.SplitHostPort(announced[0])
	if err != nil {
		return ""
	}

	return net.JoinHostPort(ap.Addr().Unmap().String(), port)
}
