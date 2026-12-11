// Package remoteadmin lets one machine administer another over the
// mutual-TLS peer connection, for headless peers that have no desktop app.
//
// The desktop app and the CLI only ever talk to their own daemon. A local
// API call carrying the Header names the peer it is for, and the
// Forwarder sends it on to that peer's admin mount, at PathPrefix on the
// peer listener. There, the Server runs it against the same local API
// services the peer's own socket serves, if the peer granted this machine
// admin: the grant is checked on every call, revoking it ends the calls
// and streams in flight, and every call is written to an audit log
// naming the peer it came from.
//
// Forwarding is a single hop: only calls that arrived on the local socket
// are forwarded, and the admin mount refuses a call that asks to be
// forwarded again. Which peers administer a machine follows their Ladulås
// tier (decision BI), so there is no grant here for a peer to forward.
package remoteadmin

import (
	"errors"
	"fmt"
	"net/http"
)

const (
	// Header names the peer a local API call is for, by its ID. Without
	// it, the call is for this machine.
	Header = "Ladulas-Sync-Remote"
	// LegacyHeader is Header under psync's name, which a `ladulas` or a
	// window from before decision BN still sends, and the daemon before it
	// still reads: a window keeps running across an upgrade of the
	// daemon. It is read as Header and sent beside it (see TargetOf), so
	// that a call meant for a peer is never served on this machine for
	// want of the name the other side knows.
	LegacyHeader = "Psync-Remote"
	// PathPrefix is where the admin mount sits on the peer listener; a
	// local API procedure path follows it.
	PathPrefix = "/ladulas.sync.admin"
	// MinProtocol is the peer protocol version that has the admin mount.
	MinProtocol = 4
	// MaxMessageBytes caps a forwarded request, as the local API caps its
	// own (localapi.MaxMessageBytes).
	MaxMessageBytes = 16 << 20
)

// Errors for refused calls.
var (
	ErrNotAdmin   = errors.New("this machine has not granted the caller admin")
	ErrRevoked    = errors.New("the caller's admin grant was revoked")
	ErrSingleHop  = errors.New("remote admin is a single hop; a forwarded call is not forwarded again")
	ErrTwoTargets = errors.New("the call names two different machines")
)

// TargetOf is the peer a call names, by Header or LegacyHeader, or empty
// for this machine. Both may be set, and must then agree.
func TargetOf(h http.Header) (string, error) {
	target, legacy := h.Get(Header), h.Get(LegacyHeader)

	switch {
	case target == "":
		return legacy, nil
	case legacy != "" && legacy != target:
		return "", fmt.Errorf("%w: %s says %q and %s %q", ErrTwoTargets, Header, target, LegacyHeader, legacy)
	}

	return target, nil
}

// SetTarget names the peer a call is for, under both names, so that a
// daemon from before decision BN forwards it too rather than serving it
// here.
func SetTarget(h http.Header, peer string) {
	h.Set(Header, peer)
	h.Set(LegacyHeader, peer)
}
