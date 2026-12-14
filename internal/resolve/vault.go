package resolve

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// Reading Vault over its HTTP API rather than through the `vault` command.
//
// The daemon used to run `vault kv get -format=json`, which made the vault
// binary a runtime dependency of every resolution, found on the PATH of
// whatever started the daemon. Under systemd, launchd or docat that is not
// the PATH of the shell somebody tested in, and a resolution that had
// worked failed with "executable file not found" after nothing more than a
// restart. The read is one GET, so it is made here, with the token the CLI
// would have used: VAULT_TOKEN; else the token_helper its configuration
// names, asked with `get`; else the ~/.vault-token `vault login` writes.
// A configured helper is still a program run, but it is one the person named
// by path, not one looked up on whatever PATH the daemon was given.

// vaultTimeout bounds one read, independently of the caller's context,
// so that a Vault that accepts the connection and says nothing does not
// hold a resolution for as long as the approval budget.
const vaultTimeout = 30 * time.Second

// vaultGet reads a KV v2 secret's fields.
func (r *resolver) vaultGet(ctx context.Context, mount, path, addr string) (map[string]string, error) {
	if addr == "" {
		return nil, fmt.Errorf("read vault %s/%s: no Vault address: set VAULT_ADDR "+
			"or the secrets configuration's default-vault-addr", mount, path)
	}

	token, err := vaultToken(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("read vault %s/%s: %w", mount, path, err)
	}

	client, err := vaultClient()
	if err != nil {
		return nil, err
	}

	endpoint := strings.TrimRight(addr, "/") + "/v1/" + escapeSegments(mount) +
		"/data/" + escapeSegments(path)

	ctx, cancel := context.WithTimeout(ctx, vaultTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("read vault %s/%s: %w", mount, path, err)
	}

	req.Header.Set("X-Vault-Token", token)

	if ns := os.Getenv("VAULT_NAMESPACE"); ns != "" {
		req.Header.Set("X-Vault-Namespace", ns)
	}

	if r.trace != nil {
		_, _ = fmt.Fprintf(r.trace, "+ GET %s\n", endpoint)
	}

	// The address comes from the caller's VAULT_ADDR or the secrets
	// configuration, which is the person's own choice of Vault; the token
	// sent to it is the one their own `vault` command would have sent.
	resp, err := client.Do(req) //nolint:gosec // the address is the configured Vault
	if err != nil {
		return nil, fmt.Errorf("read vault %s/%s: %w", mount, path, err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read vault %s/%s: %w", mount, path, err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read vault %s/%s: %s", mount, path, vaultProblem(resp.StatusCode, body))
	}

	var response struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}

	err = json.Unmarshal(body, &response)
	if err != nil {
		return nil, fmt.Errorf("parse vault response for %s/%s: %w", mount, path, err)
	}

	fields := make(map[string]string, len(response.Data.Data))

	for k, v := range response.Data.Data {
		fields[k] = fmt.Sprint(v)
	}

	return fields, nil
}

// errNoVaultToken is a read with no token to make it with.
var errNoVaultToken = errors.New("no Vault token: run `vault login`, or set VAULT_TOKEN for the daemon")

// vaultToken is the token the vault command would use: VAULT_TOKEN, then the
// configured token helper, then the file the default helper keeps.
func vaultToken(ctx context.Context, addr string) (string, error) {
	if token := strings.TrimSpace(os.Getenv("VAULT_TOKEN")); token != "" {
		return token, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", errNoVaultToken
	}

	helper, err := tokenHelper(home)
	if err != nil {
		return "", err
	}

	if helper != "" {
		return helperToken(ctx, helper, addr)
	}

	raw, err := os.ReadFile(filepath.Join(home, ".vault-token"))
	if errors.Is(err, os.ErrNotExist) {
		return "", errNoVaultToken
	}

	if err != nil {
		return "", fmt.Errorf("read ~/.vault-token: %w", err)
	}

	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", errNoVaultToken
	}

	return token, nil
}

// tokenHelperLine is the one setting of the CLI's HCL configuration read
// here: token_helper = "/path/to/helper".
var tokenHelperLine = regexp.MustCompile(`^\s*token_helper\s*=\s*"([^"]+)"\s*$`)

// tokenHelper is the token helper the vault command's configuration names
// (VAULT_CONFIG_PATH, or ~/.vault), or "" when it names none.
func tokenHelper(home string) (string, error) {
	file := os.Getenv("VAULT_CONFIG_PATH")
	if file == "" {
		file = filepath.Join(home, ".vault")
	}

	raw, err := os.ReadFile(file) //nolint:gosec // the vault command's own configuration
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read the vault configuration: %w", err)
	}

	for line := range strings.Lines(string(raw)) {
		m := tokenHelperLine.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
		if m == nil {
			continue
		}

		helper := m[1]
		if rest, ok := strings.CutPrefix(helper, "~/"); ok {
			helper = filepath.Join(home, rest)
		}

		return helper, nil
	}

	return "", nil
}

// helperToken asks a token helper for the token, which it prints on
// standard output in answer to `get`. It is given the address being read in
// VAULT_ADDR, as the vault command gives it: a helper that keeps a token per
// Vault needs to know which one is asked for.
func helperToken(ctx context.Context, helper, addr string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, vaultTimeout)
	defer cancel()

	// The helper the person configured for their own vault command, by
	// path; it is handed nothing but the word "get".
	cmd := exec.CommandContext(ctx, helper, "get") //nolint:gosec // the configured helper
	cmd.Env = append(os.Environ(), "VAULT_ADDR="+addr)

	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("ask the token helper %s: %s", helper,
				strings.TrimSpace(string(exitErr.Stderr)))
		}

		return "", fmt.Errorf("ask the token helper %s: %w", helper, err)
	}

	token := strings.TrimSpace(string(out))
	if token == "" {
		return "", errNoVaultToken
	}

	return token, nil
}

// testTransport, when set, carries every Vault read instead of the network.
var testTransport atomic.Pointer[http.RoundTripper]

// SetTestTransport makes every Vault read go through rt until the returned
// function is called. For tests that run a whole daemon and cannot name a
// Vault they could reach; nothing else calls it.
func SetTestTransport(rt http.RoundTripper) (restore func()) {
	testTransport.Store(&rt)

	return func() {
		testTransport.Store(nil)
	}
}

// vaultClient trusts the system's roots, and VAULT_CACERT's when it is set,
// as the vault command does.
func vaultClient() (*http.Client, error) {
	if rt := testTransport.Load(); rt != nil {
		return &http.Client{Transport: *rt}, nil
	}

	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("the default HTTP transport is not an *http.Transport")
	}

	transport = transport.Clone()

	if file := os.Getenv("VAULT_CACERT"); file != "" {
		pem, err := os.ReadFile(file) //nolint:gosec // the CA file the person configured
		if err != nil {
			return nil, fmt.Errorf("read VAULT_CACERT: %w", err)
		}

		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("VAULT_CACERT %s holds no certificate", file)
		}

		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}

	return &http.Client{Transport: transport}, nil
}

// vaultProblem is Vault's own account of a refusal, with the step that
// usually fixes it.
func vaultProblem(status int, body []byte) string {
	var answer struct {
		Errors []string `json:"errors"`
	}

	_ = json.Unmarshal(body, &answer)

	said := strings.Join(answer.Errors, "; ")

	switch {
	case status == http.StatusNotFound:
		return "no secret there"
	case status == http.StatusForbidden && said != "":
		return said + " (is the Vault token expired? `vault login` renews it)"
	case status == http.StatusForbidden:
		return "permission denied (is the Vault token expired? `vault login` renews it)"
	case said != "":
		return fmt.Sprintf("%s (HTTP %d)", said, status)
	default:
		return fmt.Sprintf("HTTP %d", status)
	}
}

// escapeSegments escapes each segment of a slash-separated path for a URL,
// keeping the slashes.
func escapeSegments(p string) string {
	parts := strings.Split(strings.Trim(p, "/"), "/")

	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}

	return strings.Join(parts, "/")
}
