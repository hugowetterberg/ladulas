package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

// Remote Streamable HTTP MCP servers: docat's HTTP executor, with its OAuth
// tokens in the Ladulås store rather than in files (decision BG). The broker
// pipes raw JSON-RPC through the SDK's transport rather than driving the
// SDK's client, which is the only way to forward the agent's messages
// unmodified.

// ErrNeedsLogin is a published remote server whose token is missing, expired
// beyond refresh or rejected.
var ErrNeedsLogin = errors.New("the server needs `ladulas mcp login`")

// protocolVersionHeader is the MCP protocol version header. The broker does
// not drive the SDK's client, so the transport never learns the negotiated
// version and the broker sets the header itself from the initialize result.
const protocolVersionHeader = "MCP-Protocol-Version"

// Token is what is kept for a remote server that uses OAuth: the token and
// the dynamic client registration that obtained it. It is docat's
// tokens/<server>.json, field for field, which is how the first-unlock import
// carried it into the store.
type Token struct {
	Token        *oauth2.Token `json:"token"`
	ClientID     string        `json:"client_id,omitempty"`
	ClientSecret string        `json:"client_secret,omitempty"`
	AuthServer   string        `json:"authorization_server,omitempty"`
	AuthURL      string        `json:"authorization_endpoint,omitempty"`
	TokenURL     string        `json:"token_endpoint,omitempty"`
	Scopes       []string      `json:"scopes,omitempty"`
}

// OAuthConfig rebuilds the client configuration a refresh needs.
func (t *Token) OAuthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     t.ClientID,
		ClientSecret: t.ClientSecret,
		Scopes:       t.Scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:  t.AuthURL,
			TokenURL: t.TokenURL,
		},
	}
}

// TokenStore is where the tokens live: ladulasd's store, through the control
// socket. The broker holds a token in memory for as long as a session uses
// it, and never on disk.
type TokenStore interface {
	// Load returns the server's token as JSON, reporting whether there is
	// one.
	Load(ctx context.Context, server string) ([]byte, bool, error)
	// Save replaces the server's token.
	Save(ctx context.Context, server string, token []byte) error
}

// httpServers opens Streamable HTTP sessions, with one token source per
// server shared by every session against it: two sessions refreshing on
// their own copies would both spend the same refresh token, and a server
// that rotates refresh tokens rejects the second.
type httpServers struct {
	tokens TokenStore
	logf   Logf

	mu      sync.Mutex
	sources map[string]*tokenHandler
}

func newHTTPServers(tokens TokenStore, logf Logf) *httpServers {
	return &httpServers{tokens: tokens, logf: logf, sources: map[string]*tokenHandler{}}
}

// open starts one session against a remote server.
func (h *httpServers) open(
	ctx context.Context, server, session string, entry MCPServer, o openOptions,
) (*mcpSession, error) {
	if entry.URL == "" {
		return nil, fmt.Errorf("published MCP server %q has no url", server)
	}

	handler, err := h.handler(ctx, server)
	if err != nil {
		return nil, err
	}

	version := new(atomic.Value)

	transport := &mcp.StreamableClientTransport{
		Endpoint: entry.URL,
		HTTPClient: &http.Client{
			Transport: newHeaderTransport(entry.URL, entry.Headers, version),
		},
	}

	if handler != nil {
		transport.OAuthHandler = handler
	}

	// The session outlives the call that opened it.
	sessCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))

	conn, err := transport.Connect(sessCtx)
	if err != nil {
		cancel()

		return nil, fmt.Errorf("MCP server %q: connect to %s: %w", server, entry.URL, err)
	}

	p := &httpPipe{
		ctx:     sessCtx,
		cancel:  cancel,
		conn:    conn,
		label:   childLabel(server, session),
		version: version,
	}

	startCtx, startCancel := context.WithTimeout(sessCtx, DefaultStartupTimeout)
	defer startCancel()

	s, err := newMCPSession(startCtx, p, o)
	if err != nil {
		return nil, fmt.Errorf("MCP server %q: %w", server, err)
	}

	return s, nil
}

// handler is the server's token handler, rebuilt when the stored token is
// not the one it was built from — a login since — and nil for a server with
// no token, which authenticates with its static headers alone.
func (h *httpServers) handler(ctx context.Context, server string) (*tokenHandler, error) {
	data, ok, err := h.tokens.Load(ctx, server)
	if err != nil {
		return nil, fmt.Errorf("read the token for %s: %w", server, err)
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if !ok {
		delete(h.sources, server)

		return nil, nil
	}

	if existing := h.sources[server]; existing != nil && existing.builtFrom(data) {
		if err := existing.failed(); err != nil {
			return nil, err
		}

		return existing, nil
	}

	var stored Token

	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("the stored token for %s: %w", server, err)
	}

	if stored.Token == nil {
		return nil, fmt.Errorf("%w: the stored token for %s is empty", ErrNeedsLogin, server)
	}

	handler := &tokenHandler{server: server, tokens: h.tokens, logf: h.logf, from: data, stored: &stored}
	handler.src = stored.OAuthConfig().TokenSource(context.WithoutCancel(ctx), stored.Token)
	h.sources[server] = handler

	return handler, nil
}

// tokenHandler authorizes requests from the stored token, refreshing it and
// writing the refreshed one back. It never starts an authorization flow: a
// call arriving from an agent is not the moment to open a browser.
type tokenHandler struct {
	server string
	tokens TokenStore
	logf   Logf
	// from is the stored JSON the handler was built from.
	from []byte

	mu     sync.Mutex
	src    oauth2.TokenSource
	stored *Token
	err    error
}

func (t *tokenHandler) builtFrom(data []byte) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return string(t.from) == string(data)
}

func (t *tokenHandler) failed() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.err
}

// TokenSource implements the SDK's OAuth handler.
func (t *tokenHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	return t, nil
}

// Authorize implements the SDK's OAuth handler by refusing: it is called on a
// 401 or 403, which means the stored token is gone or no longer enough.
func (t *tokenHandler) Authorize(_ context.Context, _ *http.Request, resp *http.Response) error {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}

	return t.fail(fmt.Errorf("%w: the server rejected the stored token", ErrNeedsLogin))
}

func (t *tokenHandler) fail(err error) error {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.err = err

	return err
}

// Token implements oauth2.TokenSource.
func (t *tokenHandler) Token() (*oauth2.Token, error) {
	t.mu.Lock()
	src := t.src
	t.mu.Unlock()

	tok, err := src.Token()
	if err != nil {
		// A refresh that reached an authorization server that said no
		// needs a login; one that never got there — a laptop waking with
		// DNS still coming up — does not, and a retry will do.
		var retrieve *oauth2.RetrieveError
		if errors.As(err, &retrieve) || !t.canRefresh() {
			return nil, t.fail(fmt.Errorf("%w: refreshing the token failed: %w", ErrNeedsLogin, err))
		}

		return nil, fmt.Errorf("refreshing the token failed: %w", err)
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	if t.stored.Token != nil && tok.AccessToken == t.stored.Token.AccessToken {
		return tok, nil
	}

	t.stored.Token = tok

	data, err := json.Marshal(t.stored)
	if err != nil {
		return tok, nil //nolint:nilerr // the token works; only keeping it failed.
	}

	if err := t.tokens.Save(context.Background(), t.server, data); err != nil {
		// The token still works; only the next session is affected.
		t.logf("%s: keep the refreshed token: %v", t.server, err)

		return tok, nil
	}

	t.from = data

	return tok, nil
}

func (t *tokenHandler) canRefresh() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.stored.Token != nil && t.stored.Token.RefreshToken != ""
}

// headerTransport adds the entry's static headers to requests for the
// published endpoint's host and nothing else — a redirect elsewhere must not
// carry a fixed bearer token — and fills in the protocol version header.
type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
	version *atomic.Value
	host    string
}

func newHeaderTransport(endpoint string, headers map[string]string, version *atomic.Value) *headerTransport {
	host := ""

	if u, err := url.Parse(endpoint); err == nil {
		host = u.Host
	}

	return &headerTransport{headers: headers, version: version, host: host}
}

// RoundTrip implements http.RoundTripper.
func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())

	if t.host != "" && clone.URL != nil && strings.EqualFold(clone.URL.Host, t.host) {
		for name, value := range t.headers {
			clone.Header.Set(name, value)
		}
	}

	if clone.Header.Get(protocolVersionHeader) == "" && t.version != nil {
		if v, ok := t.version.Load().(string); ok && v != "" {
			clone.Header.Set(protocolVersionHeader, v)
		}
	}

	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}

	resp, err := base.RoundTrip(clone)
	if err != nil {
		return nil, fmt.Errorf("round trip %s: %w", clone.URL.Host, err)
	}

	return resp, nil
}

// httpPipe is a Streamable HTTP session as a pipe of raw JSON-RPC.
type httpPipe struct {
	ctx     context.Context
	cancel  context.CancelFunc
	conn    mcp.Connection
	label   string
	version *atomic.Value

	closeOnce sync.Once
	closeErr  error
}

var _ pipe = (*httpPipe)(nil)

func (p *httpPipe) send(msg json.RawMessage) error {
	m, err := jsonrpc.DecodeMessage(msg)
	if err != nil {
		return fmt.Errorf("decode message for %s: %w", p.label, err)
	}

	if err := p.conn.Write(p.ctx, m); err != nil {
		return fmt.Errorf("write to %s: %w", p.label, err)
	}

	return nil
}

func (p *httpPipe) recv() (json.RawMessage, error) {
	m, err := p.conn.Read(p.ctx)
	if err != nil {
		return nil, fmt.Errorf("read from %s: %w", p.label, err)
	}

	raw, err := jsonrpc.EncodeMessage(m)
	if err != nil {
		return nil, fmt.Errorf("encode message from %s: %w", p.label, err)
	}

	p.noteProtocolVersion(raw)

	return raw, nil
}

// noteProtocolVersion remembers the version an initialize result announces.
func (p *httpPipe) noteProtocolVersion(raw json.RawMessage) {
	if v, ok := p.version.Load().(string); ok && v != "" {
		return
	}

	var m struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}

	if err := json.Unmarshal(raw, &m); err != nil {
		return
	}

	if m.Result.ProtocolVersion != "" {
		p.version.Store(m.Result.ProtocolVersion)
	}
}

// close ends the HTTP session, which sends the transport's DELETE.
func (p *httpPipe) close() error {
	p.closeOnce.Do(func() {
		p.closeErr = p.conn.Close()
		p.cancel()
	})

	if p.closeErr != nil {
		return fmt.Errorf("close %s: %w", p.label, p.closeErr)
	}

	return nil
}
