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
// forwarded again. Granting and revoking admin are refused when forwarded
// (LocalOnly), so that a compromised admin peer cannot mint further admins.
package remoteadmin

import (
	"errors"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
)

const (
	// Header names the peer a local API call is for, by its ID. Without
	// it, the call is for this machine.
	Header = "Psync-Remote"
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
	ErrLocalOnly  = errors.New("this is done only on the machine itself, never remotely")
	ErrGrantAdmin = errors.New("admin is granted only on the machine itself; " +
		"approve the peer remotely without granting admin")
	ErrNotAdmin  = errors.New("this machine has not granted the caller admin")
	ErrRevoked   = errors.New("the caller's admin grant was revoked")
	ErrSingleHop = errors.New("remote admin is a single hop; a forwarded call is not forwarded again")
)

// localOnly are the procedures that are refused when forwarded.
var localOnly = map[string]bool{
	localv1connect.AdminServiceGrantAdminProcedure:  true,
	localv1connect.AdminServiceRevokeAdminProcedure: true,
}

// LocalOnly reports whether a procedure is refused when forwarded.
func LocalOnly(procedure string) bool {
	return localOnly[procedure]
}

// grantsAdmin reports whether a request message would grant admin as a
// side effect, which a forwarded call may not.
func grantsAdmin(msg any) bool {
	switch m := msg.(type) {
	case *localv1.AddPeerRequest:
		return m.GetGrantAdmin()
	case *localv1.AcceptPeerRequest:
		return m.GetGrantAdmin()
	default:
		return false
	}
}
