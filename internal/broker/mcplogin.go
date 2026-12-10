package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// `ladulas mcp login`: docat's hpc login, with the token kept in the store
// (decision BG). The flow is dynamic client registration plus authorization
// code with PKCE against the server's advertised authorization server, with
// a loopback redirect and the browser opened on the machine that publishes
// the server.

const (
	// DefaultLoginTimeout bounds the whole flow, the time in the browser
	// included.
	DefaultLoginTimeout = 5 * time.Minute
	// DefaultRedirectHost is the loopback interface the redirect receiver
	// listens on; the port is the kernel's pick.
	DefaultRedirectHost = "127.0.0.1"
	// DefaultRedirectPath is the path of the loopback redirect URI.
	DefaultRedirectPath = "/callback"
	// DefaultClientName is what an authorization server's consent screen
	// calls this client.
	DefaultClientName  = "Ladulås"
	loginClientVersion = "1"
)

// ErrNoAuthorization is a server that let the probe in without asking for
// authorization, so there was no token to keep.
var ErrNoAuthorization = errors.New("the server asked for no authorization")

// loginOptions configures Login.
type loginOptions struct {
	timeout    time.Duration
	clientName string
	open       func(rawURL string) error
	logf       Logf
	httpClient *http.Client
}

// Login runs the MCP authorization flow for a published remote server and
// keeps the token in tokens.
func Login(ctx context.Context, server string, entry MCPServer, tokens TokenStore, logf Logf) error {
	if entry.Kind() != ServerHTTP {
		return fmt.Errorf("published MCP server %q is not a remote HTTP server", server)
	}

	if entry.URL == "" {
		return fmt.Errorf("published MCP server %q has no url", server)
	}

	if logf == nil {
		logf = discardLogf
	}

	o := loginOptions{
		timeout:    DefaultLoginTimeout,
		clientName: DefaultClientName,
		open:       openBrowser,
		logf:       logf,
		httpClient: http.DefaultClient,
	}

	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	receiver, err := newRedirectReceiver(ctx)
	if err != nil {
		return err
	}

	defer receiver.Close()

	var stored atomic.Bool

	handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{
			Metadata: &oauthex.ClientRegistrationMetadata{
				RedirectURIs: []string{receiver.RedirectURL()},
				ClientName:   o.clientName,
				GrantTypes:   []string{"authorization_code", "refresh_token"},
			},
		},
		RedirectURL:              receiver.RedirectURL(),
		RequestRefreshToken:      true,
		Client:                   o.httpClient,
		AuthorizationCodeFetcher: receiver.fetch(o),
		NewTokenSource: func(
			tctx context.Context, oc *oauth2.Config, tok *oauth2.Token,
		) (oauth2.TokenSource, error) {
			data, err := json.Marshal(tokenFromConfig(oc, tok))
			if err != nil {
				return nil, fmt.Errorf("encode the token: %w", err)
			}

			if err := tokens.Save(tctx, server, data); err != nil {
				return nil, err
			}

			stored.Store(true)

			return oc.TokenSource(tctx, tok), nil
		},
	})
	if err != nil {
		return fmt.Errorf("build the authorization handler: %w", err)
	}

	if err := probe(ctx, entry, handler, o); err != nil {
		return err
	}

	if !stored.Load() {
		return fmt.Errorf("%w: %s", ErrNoAuthorization, entry.URL)
	}

	o.logf("kept the token for %s in the Ladulås store", server)

	return nil
}

// probe opens a session against the server, which provokes the
// unauthorized response the handler answers with the authorization flow.
func probe(
	ctx context.Context, entry MCPServer, handler *auth.AuthorizationCodeHandler,
	o loginOptions,
) error {
	transport := &mcp.StreamableClientTransport{
		Endpoint: entry.URL,
		HTTPClient: &http.Client{
			Transport: newHeaderTransport(entry.URL, entry.Headers, nil),
			Timeout:   o.httpClient.Timeout,
		},
		OAuthHandler: handler,
	}

	client := mcp.NewClient(&mcp.Implementation{
		Name:    DefaultClientName,
		Version: loginClientVersion,
	}, nil)

	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", entry.URL, err)
	}

	return session.Close()
}

// tokenFromConfig is what is kept: the token, the registration that
// obtained it and the endpoints a refresh needs.
func tokenFromConfig(oc *oauth2.Config, tok *oauth2.Token) *Token {
	return &Token{
		Token:        tok,
		ClientID:     oc.ClientID,
		ClientSecret: oc.ClientSecret,
		AuthServer:   originOf(oc.Endpoint.TokenURL),
		AuthURL:      oc.Endpoint.AuthURL,
		TokenURL:     oc.Endpoint.TokenURL,
		Scopes:       oc.Scopes,
	}
}

// originOf reduces an endpoint to its scheme and host, which is as close to
// the authorization server's issuer as the exchange hands back.
func originOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}

	return u.Scheme + "://" + u.Host
}

// redirectReceiver is the loopback redirect URI's HTTP server. It accepts
// exactly one authorization response.
type redirectReceiver struct {
	listener net.Listener
	results  chan auth.AuthorizationResult
	// failures carries an authorization server's own error response, so
	// that a refused authorization ends the flow with the reason it gave
	// instead of waiting out the login timeout.
	failures chan error
	server   *http.Server
}

// newRedirectReceiver binds a loopback port for the redirect URI.
func newRedirectReceiver(ctx context.Context) (*redirectReceiver, error) {
	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "tcp", net.JoinHostPort(DefaultRedirectHost, "0"))
	if err != nil {
		return nil, fmt.Errorf("listen for the authorization redirect: %w", err)
	}

	r := &redirectReceiver{
		listener: l,
		results:  make(chan auth.AuthorizationResult, 1),
		failures: make(chan error, 1),
	}

	mux := http.NewServeMux()
	mux.HandleFunc(DefaultRedirectPath, r.handle)

	r.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		_ = r.server.Serve(l)
	}()

	return r, nil
}

// RedirectURL is the redirect URI to register and to send the browser to.
func (r *redirectReceiver) RedirectURL() string {
	return "http://" + r.listener.Addr().String() + DefaultRedirectPath
}

// Close shuts the receiver down.
func (r *redirectReceiver) Close() {
	_ = r.server.Close()
}

// handle takes the authorization response off the redirect and tells the
// operator they can close the tab.
func (r *redirectReceiver) handle(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()

	if errCode := q.Get("error"); errCode != "" {
		// The browser is told, and so is the command: an operator who
		// pressed Deny, or a server that answered invalid_scope, must
		// not be left watching the login wait out the login timeout for a
		// redirect that has already arrived.
		select {
		case r.failures <- authorizationError(errCode, q.Get("error_description")):
		default:
		}

		http.Error(w, "ladulas: authorization failed: "+errCode, http.StatusBadRequest)

		return
	}

	select {
	case r.results <- auth.AuthorizationResult{
		Code:  q.Get("code"),
		State: q.Get("state"),
		Iss:   q.Get("iss"),
	}:
	default:
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)

	_, _ = w.Write([]byte("Ladulås: authorized. You can close this tab.\n"))
}

// fetch returns the [auth.AuthorizationCodeFetcher] that opens the browser
// and waits for the redirect.
func (r *redirectReceiver) fetch(o loginOptions) auth.AuthorizationCodeFetcher {
	return func(
		ctx context.Context, args *auth.AuthorizationArgs,
	) (*auth.AuthorizationResult, error) {
		o.logf("opening %s", args.URL)

		if err := o.open(args.URL); err != nil {
			o.logf("could not open a browser (%v); open the URL above by hand", err)
		}

		select {
		case res := <-r.results:
			if res.Code == "" {
				return nil, errors.New("the authorization response carried no code")
			}

			return &res, nil
		case err := <-r.failures:
			return nil, err
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for the authorization redirect: %w", ctx.Err())
		}
	}
}

// authorizationError is what the authorization server said when it refused,
// which is the one thing the operator needs in order to know what to fix.
func authorizationError(code, description string) error {
	if description != "" {
		return fmt.Errorf("the authorization server refused: %s: %s", code, description)
	}

	return fmt.Errorf("the authorization server refused: %s", code)
}

// openBrowser opens a URL with the platform's own opener. A machine with no
// opener is not an error the caller has to handle: the URL is logged.
func openBrowser(rawURL string) error {
	var argv []string

	switch runtime.GOOS {
	case "darwin":
		argv = []string{"open", rawURL}
	case "windows":
		argv = []string{"rundll32", "url.dll,FileProtocolHandler", rawURL}
	default:
		argv = []string{"xdg-open", rawURL}
	}

	path, err := exec.LookPath(argv[0])
	if err != nil {
		return fmt.Errorf("find %s: %w", argv[0], err)
	}

	// The browser outlives ladulas mcp login, so its lifetime is not the
	// command's.
	cmd := exec.CommandContext(context.WithoutCancel(context.Background()), path, argv[1:]...)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("run %s: %w", argv[0], err)
	}

	go func() {
		_ = cmd.Wait()
	}()

	return nil
}
