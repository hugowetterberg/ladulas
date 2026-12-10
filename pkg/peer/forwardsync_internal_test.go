package peer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The sync route carries sync procedures and nothing else: a request for
// any other procedure on the peer channel, or one that climbs out of sync's
// paths, is refused before a peer is looked up, let alone called as this
// instance.
func TestForwardSyncCarriesOnlySync(t *testing.T) {
	n := &Node{}

	for _, path := range []string{
		"/ladulas.v1.PeerService/RemoteSign",
		"/ladulas.v1.AdminService/Unlock",
		"/ladulas.sync.peer.v1.SyncService/../../ladulas.v1.PeerService/RemoteSign",
	} {
		req := httptest.NewRequest(http.MethodPost, "http://route"+path, http.NoBody)
		rec := httptest.NewRecorder()

		n.ForwardSync(rec, req, "SHA256:someone")

		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}
