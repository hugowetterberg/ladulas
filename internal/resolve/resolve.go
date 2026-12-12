// Package resolve is ttrun's resolution pipeline, brought into Ladulås
// (decision BD): it parses an env file, selects the active profile,
// substitutes profile variables and resolves every {{local://...}},
// {{vault://...}} and {{api://...}} reference.
//
// It came from github.com/ttab/ttrun/resolve (MIT, TT Nyhetsbyrån AB, notice
// in NOTICE) as a package rather than a dependency, and what changed on the
// way is where its state lives. ttrun kept local:// secrets in an AES file keyed from the
// login keychain and read its configuration from ~/.config/ttrun; here the
// secrets are the Ladulås store's, handed in as a [Store] by ladulasd, and
// the configuration directory, the Vault cache and the caller's environment
// are options. Nothing in the package reaches for a path or an environment
// variable of the process it runs in, because that process is ladulasd and
// the environment that matters is the one of the program that asked.
//
// A resolution never prompts unless the caller asks it to with [WithPrompt].
package resolve

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// ErrNotFound is what a [Store] answers for a name it does not hold.
var ErrNotFound = errors.New("not found")

// Store holds named values: the local:// secrets, and the Vault cache.
type Store interface {
	Get(name string) (string, error)
	Put(name, value string) error
}

// Entry is one resolved variable.
type Entry struct {
	// Name is the variable name.
	Name string
	// Value is the resolved value.
	Value string
	// Refs are the references the value resolves from, such as
	// vault://mount/path.field, in the order they appear in the env file
	// and each once. A literal value has none.
	Refs []string
}

// Environ renders entries as NAME=value strings for a process environment.
func Environ(entries []Entry) []string {
	env := make([]string, 0, len(entries))

	for _, e := range entries {
		env = append(env, e.Name+"="+e.Value)
	}

	return env
}

// Option configures a resolution.
type Option func(*options)

type options struct {
	prompt    PromptFunc
	trace     io.Writer
	warnings  io.Writer
	secrets   Store
	cache     Store
	configDir string
	getenv    func(string) string
	seen      func(addr, path string)
}

// WithSecrets resolves local:// references from s. Without it every local://
// reference fails as missing.
func WithSecrets(s Store) Option {
	return func(o *options) { o.secrets = s }
}

// WithCache keeps values fetched from Vault in c when the configuration turns
// caching on. Without it nothing is cached across resolutions.
func WithCache(c Store) Option {
	return func(o *options) { o.cache = c }
}

// WithConfigDir reads config.json and profiles.yaml from dir. Without it the
// configuration is empty and no profile exists.
func WithConfigDir(dir string) Option {
	return func(o *options) { o.configDir = dir }
}

// WithEnviron answers VAULT_ADDR and TTRUN_PROFILE from getenv: the
// environment of the program that asked, which is not the resolver's own.
func WithEnviron(getenv func(string) string) Option {
	return func(o *options) { o.getenv = getenv }
}

// WithVaultSeen calls fn with the Vault address and the path, mount
// included and field left off, of every vault:// reference that resolves,
// from Vault or from the cache. Ladulås records them so that the paths a
// person can mark strict are the ones it has read (decision BP).
func WithVaultSeen(fn func(addr, path string)) Option {
	return func(o *options) { o.seen = fn }
}

// WithPrompt asks fn for a local:// secret that is missing from the store,
// and saves the answer. Without it a missing secret fails the resolution.
func WithPrompt(fn PromptFunc) Option {
	return func(o *options) { o.prompt = fn }
}

// WithTrace writes each vault command to w before running it, and sends the
// command's stderr there. Without it nothing is traced.
func WithTrace(w io.Writer) Option {
	return func(o *options) { o.trace = w }
}

// WithWarnings writes warnings to w, such as a profile given by the caller
// or by TTRUN_PROFILE overriding the env file's own. Without it warnings are
// dropped.
func WithWarnings(w io.Writer) Option {
	return func(o *options) { o.warnings = w }
}

// Env is an env file loaded under its effective profile and ready to be
// resolved.
type Env struct {
	// Profile is the profile that was selected, empty for none.
	Profile string
	// Entries are the env file's lines with profile variables substituted,
	// in file order.
	Entries []EnvEntry

	r *resolver
}

// Load parses an env file and prepares it for resolution. The profile is
// chosen from, in order of precedence, the profile argument, the
// caller's TTRUN_PROFILE and the env file's front matter; an
// empty profile argument defers to the other two.
func Load(envFile []byte, profile string, opts ...Option) (*Env, error) {
	var o options

	for _, opt := range opts {
		opt(&o)
	}

	ef, err := parseEnvFileBytes(envFile)
	if err != nil {
		return nil, err
	}

	name, warning := resolveProfile(profile, o.env("TTRUN_PROFILE"), ef.profile)
	if warning != "" && o.warnings != nil {
		_, _ = fmt.Fprintf(o.warnings, "ttrun: warning: %s\n", warning)
	}

	cfg, vars, err := loadEffectiveConfig(o.configDir, name)
	if err != nil {
		return nil, err
	}

	entries, err := substituteEntryVars(ef.entries, vars)
	if err != nil {
		return nil, err
	}

	return &Env{
		Profile: name,
		Entries: entries,
		r:       newResolver(cfg, vars, o),
	}, nil
}

// VaultAddr is the Vault address the env file's vault:// references resolve
// against: the caller's VAULT_ADDR, else the profile's, else the
// configuration's default. Empty when there is none.
func (e *Env) VaultAddr() string {
	addr, err := e.r.vaultAddr()
	if err != nil {
		return ""
	}

	return addr
}

// ConfiguredVaultAddrs is every Vault address the configuration in dir names:
// the default and each profile's. An address only a caller's VAULT_ADDR
// names is not among them.
func ConfiguredVaultAddrs(dir string) ([]string, error) {
	cfg, err := LoadConfig(dir)
	if err != nil {
		return nil, err
	}

	var addrs []string

	if cfg.DefaultVaultAddr != "" {
		addrs = append(addrs, cfg.DefaultVaultAddr)
	}

	profiles, err := LoadProfiles(dir)
	if err != nil {
		return nil, err
	}

	for _, p := range profiles {
		if p.Config.VaultAddr != "" {
			addrs = append(addrs, p.Config.VaultAddr)
		}
	}

	return addrs, nil
}

// Resolve resolves every entry, failing on the first one that does not
// resolve.
func (e *Env) Resolve(ctx context.Context) ([]Entry, error) {
	resolved := make([]Entry, 0, len(e.Entries))

	for _, entry := range e.Entries {
		r, err := e.ResolveEntry(ctx, entry)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", entry.Key, err)
		}

		resolved = append(resolved, r)
	}

	return resolved, nil
}

// ResolveEntry resolves a single entry.
func (e *Env) ResolveEntry(ctx context.Context, entry EnvEntry) (Entry, error) {
	value, err := e.r.interpolate(ctx, entry.Value)
	if err != nil {
		return Entry{}, err
	}

	return Entry{
		Name:  entry.Key,
		Value: value,
		Refs:  References(entry.Value),
	}, nil
}

// Pull fetches every vault path the entries refer to and stores all of
// their fields in the vault cache, whether or not caching is enabled. It
// reports the number of fields and paths cached; an env file without vault
// references caches nothing and is not an error. Each path read is reported
// to [WithVaultSeen], as a resolution's are.
func (e *Env) Pull(ctx context.Context) (fields, paths int, err error) {
	refs := collectVaultRefs(e.Entries)
	if len(refs) == 0 {
		return 0, 0, nil
	}

	addr, err := e.r.vaultAddr()
	if err != nil {
		return 0, 0, err
	}

	// Group refs by mount/path to avoid duplicate vault calls
	type pathKey struct {
		mount string
		path  string
	}

	groups := make(map[pathKey]struct{})

	for _, ref := range refs {
		v, err := parseVaultRef(ref)
		if err != nil {
			return 0, 0, err
		}

		groups[pathKey{mount: v.mount, path: v.path}] = struct{}{}
	}

	for pk := range groups {
		got, err := e.r.vaultGet(ctx, pk.mount, pk.path, addr)
		if err != nil {
			return 0, 0, err
		}

		// A pull reads the path as a resolution does, so it is seen
		// as one is (decision BP): what the Secrets page offers to
		// mark is what has been read, by whichever route.
		e.r.saw(addr, vaultRef{mount: pk.mount, path: pk.path})

		err = e.r.cacheFields(addr, pk.mount, pk.path, got)
		if err != nil {
			return 0, 0, err
		}

		fields += len(got)
	}

	return fields, len(groups), nil
}

// Resolve loads an env file and resolves every entry: [Load] followed by
// [Env.Resolve].
func Resolve(ctx context.Context, envFile []byte, profile string, opts ...Option) ([]Entry, error) {
	env, err := Load(envFile, profile, opts...)
	if err != nil {
		return nil, err
	}

	return env.Resolve(ctx)
}

func (o options) env(name string) string {
	if o.getenv == nil {
		return ""
	}

	return o.getenv(name)
}

// Values resolves named values that do not come from an env file: the
// environment and headers of a published MCP server, and a published
// command's environment (decision BQ). Each value may reference secrets in
// the env file syntax; no profile applies, so the global configuration's
// Vault address and api:// template are the ones used.
func Values(ctx context.Context, values map[string]string, opts ...Option) (map[string]string, error) {
	var o options

	for _, opt := range opts {
		opt(&o)
	}

	cfg, err := LoadConfig(o.configDir)
	if err != nil {
		return nil, err
	}

	r := newResolver(cfg, map[string]string{}, o)
	out := make(map[string]string, len(values))

	for name, value := range values {
		resolved, err := r.interpolate(ctx, value)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", name, err)
		}

		out[name] = resolved
	}

	return out, nil
}
