package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

func TestVaultHealthReadsSysHealth(t *testing.T) {
	var body string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sys/health" || r.Header.Get("X-Vault-Token") != "" {
			http.NotFound(w, r)

			return
		}

		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	ctx := context.Background()

	for _, c := range []struct {
		body string
		want ladulasv1.VaultHealthResponse_State
	}{
		{`{"initialized":true,"sealed":false,"version":"1.18.0"}`, ladulasv1.VaultHealthResponse_STATE_REACHABLE},
		{`{"initialized":true,"sealed":true}`, ladulasv1.VaultHealthResponse_STATE_SEALED},
		{`{"initialized":false,"sealed":true}`, ladulasv1.VaultHealthResponse_STATE_SEALED},
		{`<html>a proxy</html>`, ladulasv1.VaultHealthResponse_STATE_UNREACHABLE},
	} {
		body = c.body

		if got := checkVaultHealth(ctx, srv.URL+"/", time.Second); got.GetState() != c.want {
			t.Errorf("%s: %v (%s), want %v", c.body, got.GetState(), got.GetDetail(), c.want)
		}
	}

	if got := checkVaultHealth(ctx, "", time.Second); got.GetState() != ladulasv1.VaultHealthResponse_STATE_NOT_SET {
		t.Errorf("no address: %v", got.GetState())
	}

	srv.Close()

	if got := checkVaultHealth(ctx, srv.URL, time.Second); got.GetState() != ladulasv1.VaultHealthResponse_STATE_UNREACHABLE {
		t.Errorf("a closed server: %v", got.GetState())
	}
}
