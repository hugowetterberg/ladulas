package resolve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
)

// PromptFunc is asked for the value of a local:// secret the store does not
// hold. The value it returns is saved to the store.
type PromptFunc func(path string) (string, error)

type resolver struct {
	secrets    Store
	cache      Store
	cfg        Config
	vars       map[string]string
	vaultCache map[string]map[string]string
	prompt     PromptFunc
	trace      io.Writer
	getenv     func(string) string
	seen       func(addr, path string)
	apiDepth   int
}

func newResolver(cfg Config, vars map[string]string, o options) *resolver {
	secrets := o.secrets
	if secrets == nil {
		secrets = NewMemoryStore()
	}

	cache := o.cache
	if cache == nil {
		cache = NewMemoryStore()
	}

	return &resolver{
		secrets:    secrets,
		cache:      cache,
		getenv:     o.env,
		seen:       o.seen,
		cfg:        cfg,
		vars:       vars,
		vaultCache: make(map[string]map[string]string),
		prompt:     o.prompt,
		trace:      o.trace,
	}
}

func (r *resolver) resolve(ctx context.Context, ref string) (string, error) {
	if strings.HasPrefix(ref, "vault://") {
		return r.resolveVault(ctx, ref)
	}

	if strings.HasPrefix(ref, "api://") {
		return r.resolveAPI(ctx, ref)
	}

	if !strings.HasPrefix(ref, "local://") {
		return "", fmt.Errorf("secret reference %q has no recognised scheme; use {{local://%s}}, {{vault://...}} or {{api://...}}", ref, ref)
	}

	path := strings.TrimPrefix(ref, "local://")

	value, err := r.secrets.Get(path)
	if err == nil {
		return value, nil
	}

	if !errors.Is(err, ErrNotFound) {
		return "", err
	}

	if r.prompt == nil {
		return "", fmt.Errorf("secret %q not found in store", path)
	}

	value, err = r.prompt(path)
	if err != nil {
		return "", err
	}

	err = r.secrets.Put(path, value)
	if err != nil {
		return "", err
	}

	return value, nil
}

// interpolate resolves every reference in value.
func (r *resolver) interpolate(ctx context.Context, value string) (string, error) {
	return interpolate(value, func(ref string) (string, error) {
		return r.resolve(ctx, ref)
	})
}

// defaultAPIEndpointTemplate is used when neither the active profile nor
// the global config supplies one. It encodes the standard elephant pattern
// of "<api>.api.<base_host>" where base_host lives in Vault under a path
// derived from the profile's ${base_path} and ${vault_prefix} variables.
const defaultAPIEndpointTemplate = `https://${api}.api.{{vault://${base_path:secret/elephant-dev}/${vault_prefix}/env/base.base_host}}`

// resolveAPI handles {{api://name}} references. It first consults the
// active profile's APIEndpoints map for an explicit override; failing that
// it expands the configured api-endpoint-template (falling back to
// defaultAPIEndpointTemplate), substituting ${api} and the profile's
// variables, then interpolating any nested {{vault://...}} or
// {{local://...}} references in the template output.
//
// An optional URL-part suffix may be appended as {{api://name/part}}: the
// base URL is resolved as above and then parsed, returning the named part
// (scheme, host, hostname, port, path, user, password, query, fragment).
func (r *resolver) resolveAPI(ctx context.Context, ref string) (string, error) {
	rest := strings.TrimPrefix(ref, "api://")
	if rest == "" {
		return "", fmt.Errorf("invalid api reference %q: missing name", ref)
	}

	if strings.ContainsAny(rest, "{}") {
		return "", fmt.Errorf("invalid api reference %q: name may not contain '{' or '}'", ref)
	}

	name, part, _ := strings.Cut(rest, "/")

	if name == "" {
		return "", fmt.Errorf("invalid api reference %q: missing name", ref)
	}

	if strings.Contains(part, "/") {
		return "", fmt.Errorf("invalid api reference %q: only one URL part may be requested", ref)
	}

	base, err := r.resolveAPIBase(ctx, ref, name)
	if err != nil {
		return "", err
	}

	if part == "" {
		return base, nil
	}

	return apiURLPart(ref, base, part)
}

func (r *resolver) resolveAPIBase(ctx context.Context, ref, name string) (string, error) {
	if override, ok := r.cfg.APIEndpoints[name]; ok {
		return override, nil
	}

	if r.apiDepth >= 8 {
		return "", fmt.Errorf("api-endpoint-template recursion limit reached resolving %q", ref)
	}

	template := r.cfg.APIEndpointTemplate
	if template == "" {
		template = defaultAPIEndpointTemplate
	}

	vars := make(map[string]string, len(r.vars)+1)

	for k, v := range r.vars {
		vars[k] = v
	}

	vars["api"] = name

	substituted, err := substituteVars(template, vars)
	if err != nil {
		return "", fmt.Errorf("expand api-endpoint-template: %w", err)
	}

	r.apiDepth++
	defer func() { r.apiDepth-- }()

	return r.interpolate(ctx, substituted)
}

func apiURLPart(ref, rawURL, part string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse api url for %q: %w", ref, err)
	}

	switch part {
	case "scheme":
		return u.Scheme, nil
	case "host":
		return u.Host, nil
	case "hostname":
		return u.Hostname(), nil
	case "port":
		return u.Port(), nil
	case "path":
		return u.Path, nil
	case "user":
		if u.User == nil {
			return "", nil
		}

		return u.User.Username(), nil
	case "password":
		if u.User == nil {
			return "", nil
		}

		pw, _ := u.User.Password()

		return pw, nil
	case "query":
		return u.RawQuery, nil
	case "fragment":
		return u.Fragment, nil
	default:
		return "", fmt.Errorf("invalid api reference %q: unknown URL part %q (supported: scheme, host, hostname, port, path, user, password, query, fragment)", ref, part)
	}
}

type vaultRef struct {
	mount string
	path  string
	field string
}

func parseVaultRef(ref string) (vaultRef, error) {
	// vault://mount/path/to/secret.field
	trimmed := strings.TrimPrefix(ref, "vault://")

	slashIdx := strings.Index(trimmed, "/")
	if slashIdx == -1 {
		return vaultRef{}, fmt.Errorf("invalid vault reference %q: missing path", ref)
	}

	mount := trimmed[:slashIdx]
	rest := trimmed[slashIdx+1:]

	dotIdx := strings.LastIndex(rest, ".")
	if dotIdx == -1 {
		return vaultRef{}, fmt.Errorf("invalid vault reference %q: missing field (use path.field)", ref)
	}

	return vaultRef{
		mount: mount,
		path:  rest[:dotIdx],
		field: rest[dotIdx+1:],
	}, nil
}

func (r *resolver) vaultAddr() (string, error) {
	if addr := r.getenv("VAULT_ADDR"); addr != "" {
		return addr, nil
	}

	if r.cfg.DefaultVaultAddr != "" {
		return r.cfg.DefaultVaultAddr, nil
	}

	return "", errors.New("VAULT_ADDR is not set and no default is configured\n" +
		"  Set it with: export VAULT_ADDR=https://your-vault.server\n" +
		"  Or configure a default: ttrun configure default-vault-addr https://your-vault.server")
}

// vaultCacheKey returns the cache.yaml key for a vault reference under a
// given Vault address. The form is "<host>/<mount>/<path>.<field>" so that
// caches from different vault servers don't collide.
func vaultCacheKey(addr, ref string) (string, error) {
	u, err := url.Parse(addr)
	if err != nil {
		return "", fmt.Errorf("parse vault address: %w", err)
	}

	trimmed := strings.TrimPrefix(ref, "vault://")

	return u.Host + "/" + trimmed, nil
}

func (r *resolver) resolveVault(ctx context.Context, ref string) (string, error) {
	v, err := parseVaultRef(ref)
	if err != nil {
		return "", err
	}

	addr, err := r.vaultAddr()
	if err != nil {
		return "", err
	}

	// Check persistent cache before falling back to vault.
	if r.cfg.Cache {
		ck, err := vaultCacheKey(addr, ref)
		if err != nil {
			return "", err
		}

		cached, err := r.cache.Get(ck)
		if err == nil {
			r.saw(addr, v)

			return cached, nil
		}

		if !errors.Is(err, ErrNotFound) {
			return "", err
		}
	}

	cacheKey := v.mount + "/" + v.path

	fields, ok := r.vaultCache[cacheKey]
	if !ok {
		fields, err = r.vaultGet(ctx, v.mount, v.path, addr)
		if err != nil {
			return "", err
		}

		r.vaultCache[cacheKey] = fields
	}

	if r.cfg.Cache {
		err = r.cacheFields(addr, v.mount, v.path, fields)
		if err != nil {
			return "", err
		}
	}

	value, ok := fields[v.field]
	if !ok {
		return "", fmt.Errorf("vault secret %s/%s has no field %q", v.mount, v.path, v.field)
	}

	r.saw(addr, v)

	return value, nil
}

// saw tells the WithVaultSeen callback that a path resolved.
func (r *resolver) saw(addr string, v vaultRef) {
	if r.seen != nil {
		r.seen(addr, v.mount+"/"+v.path)
	}
}

func (r *resolver) cacheFields(addr, mount, path string, fields map[string]string) error {
	for fieldName, fieldVal := range fields {
		ck, err := vaultCacheKey(addr, "vault://"+mount+"/"+path+"."+fieldName)
		if err != nil {
			return err
		}

		err = r.cache.Put(ck, fieldVal)
		if err != nil {
			return fmt.Errorf("cache vault secret: %w", err)
		}
	}

	return nil
}

func (r *resolver) vaultGet(ctx context.Context, mount, path, addr string) (map[string]string, error) {
	args := []string{"kv", "get", "-mount=" + mount, "-format=json", path}

	cmd := exec.CommandContext(ctx, "vault", args...)

	extraEnv := []string{"VAULT_ADDR=" + addr}

	cmd.Env = append(os.Environ(), extraEnv...)

	if r.trace != nil {
		parts := append(extraEnv, cmd.Args...)
		_, _ = fmt.Fprintf(r.trace, "+ %s\n", strings.Join(parts, " "))

		cmd.Stderr = r.trace
	}

	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("vault kv get %s/%s: %s", mount, path, strings.TrimSpace(string(exitErr.Stderr)))
		}

		return nil, fmt.Errorf("vault kv get %s/%s: %w", mount, path, err)
	}

	var response struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}

	err = json.Unmarshal(out, &response)
	if err != nil {
		return nil, fmt.Errorf("parse vault response for %s/%s: %w", mount, path, err)
	}

	fields := make(map[string]string, len(response.Data.Data))

	for k, v := range response.Data.Data {
		fields[k] = fmt.Sprint(v)
	}

	return fields, nil
}
