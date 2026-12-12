package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/internal/resolve"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
)

// vaultHealthTimeout bounds the Secrets page's reachability check: long
// enough for a Vault across a VPN, short enough that a page drawn while it
// is down does not sit on "Checking…".
const vaultHealthTimeout = 3 * time.Second

// VaultHealth asks the configured Vault address's sys/health (decision BQ),
// for the pill on the Secrets page's Vault card.
//
// It is safe to make on a caller's behalf: the request carries no token and
// no credential of this machine's, sys/health is unauthenticated on every
// Vault, and the address is config.json's, not the caller's, so the call
// can reach nothing a caller chose.
func (s *controlService) VaultHealth(
	ctx context.Context, _ *connect.Request[ladulasv1.VaultHealthRequest],
) (*connect.Response[ladulasv1.VaultHealthResponse], error) {
	cfg, err := resolve.LoadConfig(s.app.Config.SecretsConfigDir())
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	return connect.NewResponse(checkVaultHealth(ctx, cfg.DefaultVaultAddr, vaultHealthTimeout)), nil
}

// checkVaultHealth is VaultHealth for an address.
func checkVaultHealth(ctx context.Context, addr string, timeout time.Duration) *ladulasv1.VaultHealthResponse {
	out := &ladulasv1.VaultHealthResponse{Address: addr}

	if strings.TrimSpace(addr) == "" {
		out.State = ladulasv1.VaultHealthResponse_STATE_NOT_SET

		return out
	}

	unreachable := func(detail string) *ladulasv1.VaultHealthResponse {
		out.State = ladulasv1.VaultHealthResponse_STATE_UNREACHABLE
		out.Detail = detail

		return out
	}

	base, err := url.Parse(strings.TrimRight(addr, "/"))
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return unreachable(fmt.Sprintf("%q is not an http or https address", addr))
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Every state answers 200 rather than a code a proxy might also send,
	// and the body says which.
	health := base.JoinPath("v1", "sys", "health")
	health.RawQuery = "standbyok=true&perfstandbyok=true&sealedcode=200&uninitcode=200&drsecondarycode=200"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, health.String(), nil)
	if err != nil {
		return unreachable(err.Error())
	}

	// A client of its own, so that nothing set on the default one — and
	// no cookie, no redirect to somewhere else — rides along.
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	resp, err := client.Do(req)
	if err != nil {
		return unreachable(err.Error())
	}

	defer func() { _ = resp.Body.Close() }()

	var body struct {
		Initialized *bool  `json:"initialized"`
		Sealed      bool   `json:"sealed"`
		Version     string `json:"version"`
	}

	if resp.StatusCode != http.StatusOK {
		return unreachable(fmt.Sprintf("sys/health answered %s", resp.Status))
	}

	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body); err != nil || body.Initialized == nil {
		return unreachable("the address does not answer as a Vault")
	}

	switch {
	case !*body.Initialized:
		out.State = ladulasv1.VaultHealthResponse_STATE_SEALED
		out.Detail = "not initialised"
	case body.Sealed:
		out.State = ladulasv1.VaultHealthResponse_STATE_SEALED
		out.Detail = "sealed"
	default:
		out.State = ladulasv1.VaultHealthResponse_STATE_REACHABLE
		out.Detail = strings.TrimSpace("Vault " + body.Version)
	}

	return out
}
