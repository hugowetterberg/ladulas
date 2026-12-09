package resolve

import (
	"strings"
	"testing"
)

func TestParseEnvFile(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		want        []EnvEntry
		wantProfile string
		wantErr     bool
	}{
		{
			name:    "normal lines",
			content: "FOO=bar\nBAZ=qux\n",
			want: []EnvEntry{
				{Key: "FOO", Value: "bar"},
				{Key: "BAZ", Value: "qux"},
			},
		},
		{
			name:    "comments and blank lines",
			content: "# comment\n\nFOO=bar\n  # indented comment\n\n",
			want: []EnvEntry{
				{Key: "FOO", Value: "bar"},
			},
		},
		{
			name:    "equals in value",
			content: "DB_URL=postgres://user:p=w@host/db\n",
			want: []EnvEntry{
				{Key: "DB_URL", Value: "postgres://user:p=w@host/db"},
			},
		},
		{
			name:    "template in value",
			content: "SECRET={{path/to/secret}}\n",
			want: []EnvEntry{
				{Key: "SECRET", Value: "{{path/to/secret}}"},
			},
		},
		{
			name:    "malformed line",
			content: "NOEQUALS\n",
			wantErr: true,
		},
		{
			name:    "empty file",
			content: "",
			want:    nil,
		},
		{
			name:        "front matter with profile",
			content:     "profile: staging\n---\nFOO=bar\n",
			wantProfile: "staging",
			want: []EnvEntry{
				{Key: "FOO", Value: "bar"},
			},
		},
		{
			name:    "front matter with no profile",
			content: "other: value\n---\nFOO=bar\n",
			want: []EnvEntry{
				{Key: "FOO", Value: "bar"},
			},
		},
		{
			name:        "front matter only",
			content:     "profile: prod\n---\n",
			wantProfile: "prod",
			want:        nil,
		},
		{
			name:    "no front matter separator",
			content: "FOO=bar\n",
			want: []EnvEntry{
				{Key: "FOO", Value: "bar"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseEnvFileBytes([]byte(tt.content))
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got.profile != tt.wantProfile {
				t.Errorf("profile = %q, want %q", got.profile, tt.wantProfile)
			}

			if len(got.entries) != len(tt.want) {
				t.Fatalf("got %d entries, want %d", len(got.entries), len(tt.want))
			}

			for i := range got.entries {
				if got.entries[i] != tt.want[i] {
					t.Errorf("entry[%d] = %+v, want %+v", i, got.entries[i], tt.want[i])
				}
			}
		})
	}
}

func TestVaultAddr(t *testing.T) {
	tests := []struct {
		name    string
		envAddr string
		cfgAddr string
		want    string
		wantErr bool
	}{
		{
			name:    "from environment",
			envAddr: "https://env.vault",
			cfgAddr: "https://cfg.vault",
			want:    "https://env.vault",
		},
		{
			name:    "from config",
			cfgAddr: "https://cfg.vault",
			want:    "https://cfg.vault",
		},
		{
			name:    "neither set",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newResolver(Config{DefaultVaultAddr: tt.cfgAddr}, nil, options{
				getenv: func(name string) string {
					if name == "VAULT_ADDR" {
						return tt.envAddr
					}

					return ""
				},
			})

			got, err := r.vaultAddr()
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseVaultRef(t *testing.T) {
	tests := []struct {
		name    string
		ref     string
		want    vaultRef
		wantErr bool
	}{
		{
			name: "standard ref",
			ref:  "vault://ele000-stage/services/docbrowser/credentials.client_id",
			want: vaultRef{
				mount: "ele000-stage",
				path:  "services/docbrowser/credentials",
				field: "client_id",
			},
		},
		{
			name: "dot in path",
			ref:  "vault://mount/path/secret.name.field",
			want: vaultRef{
				mount: "mount",
				path:  "path/secret.name",
				field: "field",
			},
		},
		{
			name:    "missing path",
			ref:     "vault://mount",
			wantErr: true,
		},
		{
			name:    "missing field",
			ref:     "vault://mount/path/secret",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseVaultRef(tt.ref)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestHasLocalRefs(t *testing.T) {
	tests := []struct {
		name    string
		entries []EnvEntry
		want    bool
	}{
		{
			name:    "no refs",
			entries: []EnvEntry{{Key: "A", Value: "plain"}},
			want:    false,
		},
		{
			name:    "local ref",
			entries: []EnvEntry{{Key: "A", Value: "{{local://secret/path}}"}},
			want:    true,
		},
		{
			name:    "vault ref only",
			entries: []EnvEntry{{Key: "A", Value: "{{vault://mount/path.field}}"}},
			want:    false,
		},
		{
			name: "mixed refs",
			entries: []EnvEntry{
				{Key: "A", Value: "{{vault://mount/path.field}}"},
				{Key: "B", Value: "{{local://secret/path}}"},
			},
			want: true,
		},
		{
			name:    "bare path not detected as local",
			entries: []EnvEntry{{Key: "A", Value: "{{secret/path}}"}},
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := hasLocalRefs(tt.entries)
			if got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestInterpolate(t *testing.T) {
	mockResolve := func(path string) (string, error) {
		return "SECRET(" + path + ")", nil
	}

	tests := []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{
			name:  "no templates",
			value: "plain-value",
			want:  "plain-value",
		},
		{
			name:  "single template",
			value: "{{secret/path}}",
			want:  "SECRET(secret/path)",
		},
		{
			name:  "template with surrounding text",
			value: "prefix-{{secret/path}}-suffix",
			want:  "prefix-SECRET(secret/path)-suffix",
		},
		{
			name:  "multiple templates",
			value: "{{a}}-{{b}}",
			want:  "SECRET(a)-SECRET(b)",
		},
		{
			name:    "unclosed template",
			value:   "{{unclosed",
			wantErr: true,
		},
		{
			name:  "empty value",
			value: "",
			want:  "",
		},
		{
			name:  "literal braces without double",
			value: "{single}",
			want:  "{single}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := interpolate(tt.value, mockResolve)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestVaultCacheKey(t *testing.T) {
	tests := []struct {
		name    string
		addr    string
		ref     string
		want    string
		wantErr bool
	}{
		{
			name: "standard https",
			addr: "https://vault.example.com",
			ref:  "vault://secret/myapp/creds.password",
			want: "vault.example.com/secret/myapp/creds.password",
		},
		{
			name: "with port",
			addr: "https://vault.example.com:8200",
			ref:  "vault://mount/path.field",
			want: "vault.example.com:8200/mount/path.field",
		},
		{
			name: "http address",
			addr: "http://localhost:8200",
			ref:  "vault://kv/data.key",
			want: "localhost:8200/kv/data.key",
		},
		{
			name:    "invalid addr",
			addr:    "://bad",
			ref:     "vault://mount/path.field",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := vaultCacheKey(tt.addr, tt.ref)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCollectVaultRefs(t *testing.T) {
	tests := []struct {
		name    string
		entries []EnvEntry
		want    []string
	}{
		{
			name:    "no refs",
			entries: []EnvEntry{{Key: "A", Value: "plain"}},
			want:    nil,
		},
		{
			name:    "local ref only",
			entries: []EnvEntry{{Key: "A", Value: "{{local://secret/path}}"}},
			want:    nil,
		},
		{
			name: "single vault ref",
			entries: []EnvEntry{
				{Key: "A", Value: "{{vault://mount/path.field}}"},
			},
			want: []string{"vault://mount/path.field"},
		},
		{
			name: "multiple unique refs",
			entries: []EnvEntry{
				{Key: "A", Value: "{{vault://m/p.f1}}"},
				{Key: "B", Value: "{{vault://m/p.f2}}"},
			},
			want: []string{"vault://m/p.f1", "vault://m/p.f2"},
		},
		{
			name: "deduplicates",
			entries: []EnvEntry{
				{Key: "A", Value: "{{vault://m/p.f}}"},
				{Key: "B", Value: "{{vault://m/p.f}}"},
			},
			want: []string{"vault://m/p.f"},
		},
		{
			name: "mixed refs",
			entries: []EnvEntry{
				{Key: "A", Value: "{{local://secret/local}}"},
				{Key: "B", Value: "{{vault://m/p.f}}"},
				{Key: "C", Value: "prefix-{{vault://m2/p2.f2}}-suffix"},
			},
			want: []string{"vault://m/p.f", "vault://m2/p2.f2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := collectVaultRefs(tt.entries)

			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}

			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("ref[%d] = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestSubstituteVars(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		vars    map[string]string
		want    string
		wantErr bool
	}{
		{
			name:  "no variables",
			value: "plain-value",
			vars:  map[string]string{"foo": "bar"},
			want:  "plain-value",
		},
		{
			name:  "single variable",
			value: "${env}",
			vars:  map[string]string{"env": "staging"},
			want:  "staging",
		},
		{
			name:  "variable with surrounding text",
			value: "prefix-${env}-suffix",
			vars:  map[string]string{"env": "prod"},
			want:  "prefix-prod-suffix",
		},
		{
			name:  "multiple variables",
			value: "${a}-${b}",
			vars:  map[string]string{"a": "x", "b": "y"},
			want:  "x-y",
		},
		{
			name:    "undefined variable",
			value:   "${missing}",
			vars:    map[string]string{},
			wantErr: true,
		},
		{
			name:    "unclosed variable",
			value:   "${unclosed",
			vars:    map[string]string{},
			wantErr: true,
		},
		{
			name:  "empty vars no placeholders",
			value: "plain",
			vars:  map[string]string{},
			want:  "plain",
		},
		{
			name:  "variable inside template ref",
			value: "{{local://${env}/secret}}",
			vars:  map[string]string{"env": "staging"},
			want:  "{{local://staging/secret}}",
		},
		{
			name:  "literal single dollar",
			value: "$notavar",
			vars:  map[string]string{},
			want:  "$notavar",
		},
		{
			name:  "default used when undefined",
			value: "${missing:fallback}",
			vars:  map[string]string{},
			want:  "fallback",
		},
		{
			name:  "default ignored when defined",
			value: "${env:fallback}",
			vars:  map[string]string{"env": "staging"},
			want:  "staging",
		},
		{
			name:  "empty default",
			value: "${missing:}",
			vars:  map[string]string{},
			want:  "",
		},
		{
			name:  "quoted default",
			value: `${missing:"hello world"}`,
			vars:  map[string]string{},
			want:  "hello world",
		},
		{
			name:  "quoted default with escaped quotes",
			value: `${missing:"This \"should\" be enough {}"}`,
			vars:  map[string]string{},
			want:  `This "should" be enough {}`,
		},
		{
			name:  "quoted default with braces",
			value: `${missing:"a}b"}`,
			vars:  map[string]string{},
			want:  "a}b",
		},
		{
			name:  "numeric default",
			value: "${count:0}",
			vars:  map[string]string{},
			want:  "0",
		},
		{
			name:  "default with surrounding text",
			value: "prefix-${missing:val}-suffix",
			vars:  map[string]string{},
			want:  "prefix-val-suffix",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := substituteVars(tt.value, tt.vars)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}

				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSubstituteEntryVars(t *testing.T) {
	t.Run("nil vars errors on variable ref", func(t *testing.T) {
		entries := []EnvEntry{{Key: "A", Value: "${foo}"}}

		_, err := substituteEntryVars(entries, nil)
		if err == nil {
			t.Fatal("expected error for undefined variable with nil vars")
		}
	})

	t.Run("nil vars passes through plain values", func(t *testing.T) {
		entries := []EnvEntry{{Key: "A", Value: "plain"}}

		got, err := substituteEntryVars(entries, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got[0].Value != "plain" {
			t.Errorf("expected passthrough, got %q", got[0].Value)
		}
	})

	t.Run("substitutes with vars", func(t *testing.T) {
		entries := []EnvEntry{
			{Key: "A", Value: "${env}-value"},
			{Key: "B", Value: "plain"},
		}
		vars := map[string]string{"env": "staging"}

		got, err := substituteEntryVars(entries, vars)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if got[0].Value != "staging-value" {
			t.Errorf("got %q, want %q", got[0].Value, "staging-value")
		}

		if got[1].Value != "plain" {
			t.Errorf("got %q, want %q", got[1].Value, "plain")
		}
	})
}

func TestResolveProfile(t *testing.T) {
	tests := []struct {
		name        string
		flagProfile string
		envProfile  string
		fmProfile   string
		want        string
		wantWarning bool
	}{
		{
			name: "all empty",
			want: "",
		},
		{
			name:      "front matter only",
			fmProfile: "staging",
			want:      "staging",
		},
		{
			name:       "env var only",
			envProfile: "prod",
			want:       "prod",
		},
		{
			name:        "flag only",
			flagProfile: "dev",
			want:        "dev",
		},
		{
			name:        "flag overrides env var",
			flagProfile: "dev",
			envProfile:  "prod",
			want:        "dev",
		},
		{
			name:        "flag overrides front matter",
			flagProfile: "dev",
			fmProfile:   "staging",
			want:        "dev",
			wantWarning: true,
		},
		{
			name:        "env var overrides front matter",
			envProfile:  "prod",
			fmProfile:   "staging",
			want:        "prod",
			wantWarning: true,
		},
		{
			name:        "flag overrides both",
			flagProfile: "dev",
			envProfile:  "prod",
			fmProfile:   "staging",
			want:        "dev",
			wantWarning: true,
		},
		{
			name:       "same env var and front matter no warning",
			envProfile: "staging",
			fmProfile:  "staging",
			want:       "staging",
		},
		{
			name:        "same flag and front matter no warning",
			flagProfile: "staging",
			fmProfile:   "staging",
			want:        "staging",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {

			got, warning := resolveProfile(tt.flagProfile, tt.envProfile, tt.fmProfile)
			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}

			if (warning != "") != tt.wantWarning {
				t.Errorf("warning = %q, want a warning: %v", warning, tt.wantWarning)
			}
		})
	}
}

func TestMergeProfileConfig(t *testing.T) {
	t.Run("override vault addr", func(t *testing.T) {
		base := Config{DefaultVaultAddr: "https://base.vault", Cache: false}
		p := Profile{Config: ProfileConfig{VaultAddr: "https://profile.vault"}}

		got := mergeProfileConfig(base, p)

		if got.DefaultVaultAddr != "https://profile.vault" {
			t.Errorf("VaultAddr = %q, want %q", got.DefaultVaultAddr, "https://profile.vault")
		}

		if got.Cache != false {
			t.Error("Cache should remain false")
		}
	})

	t.Run("override cache", func(t *testing.T) {
		base := Config{DefaultVaultAddr: "https://base.vault", Cache: false}
		v := true
		p := Profile{Config: ProfileConfig{Cache: &v}}

		got := mergeProfileConfig(base, p)

		if got.DefaultVaultAddr != "https://base.vault" {
			t.Errorf("VaultAddr = %q, want %q", got.DefaultVaultAddr, "https://base.vault")
		}

		if got.Cache != true {
			t.Error("Cache should be true")
		}
	})

	t.Run("no overrides", func(t *testing.T) {
		base := Config{DefaultVaultAddr: "https://base.vault", Cache: true}
		p := Profile{}

		got := mergeProfileConfig(base, p)

		if got.DefaultVaultAddr != "https://base.vault" {
			t.Errorf("VaultAddr = %q, want %q", got.DefaultVaultAddr, "https://base.vault")
		}

		if got.Cache != true {
			t.Error("Cache should remain true")
		}
	})

	t.Run("cache false override", func(t *testing.T) {
		base := Config{Cache: true}
		v := false
		p := Profile{Config: ProfileConfig{Cache: &v}}

		got := mergeProfileConfig(base, p)

		if got.Cache != false {
			t.Error("Cache should be false")
		}
	})
}

func TestResolveAPI(t *testing.T) {
	t.Run("override returned without expanding template", func(t *testing.T) {
		cfg := Config{
			APIEndpointTemplate: "https://${api}.example.com",
			APIEndpoints:        map[string]string{"repository": "http://localhost:1080"},
		}

		r := newResolver(cfg, nil, options{})

		got, err := r.resolve(t.Context(), "api://repository")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		if got != "http://localhost:1080" {
			t.Errorf("got %q, want %q", got, "http://localhost:1080")
		}
	})

	t.Run("template substitutes ${api} and profile vars", func(t *testing.T) {
		cfg := Config{
			APIEndpointTemplate: "https://${api}.api.${base_host}",
		}
		vars := map[string]string{"base_host": "stage.elephant.example"}

		r := newResolver(cfg, vars, options{})

		got, err := r.resolve(t.Context(), "api://repository")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		want := "https://repository.api.stage.elephant.example"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("template uses default for missing var", func(t *testing.T) {
		cfg := Config{
			APIEndpointTemplate: "https://${api}.api.${base_host:default.example}",
		}

		r := newResolver(cfg, nil, options{})

		got, err := r.resolve(t.Context(), "api://docbrowser")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		want := "https://docbrowser.api.default.example"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("falls back to default template when none configured", func(t *testing.T) {
		// The default template references vault, so resolution will fail
		// at vault lookup time. We only assert that the failure happens in
		// the vault layer (i.e. that we did expand the default template),
		// not in the api layer.
		r := newResolver(Config{}, map[string]string{"vault_prefix": "stage"}, options{})

		_, err := r.resolve(t.Context(), "api://repository")
		if err == nil {
			t.Fatal("expected vault lookup error, got nil")
		}

		if strings.Contains(err.Error(), "no api-endpoint-template configured") {
			t.Errorf("default template should have been used; got %v", err)
		}
	})

	t.Run("empty name rejected", func(t *testing.T) {
		r := newResolver(Config{APIEndpointTemplate: "x"}, nil, options{})

		_, err := r.resolve(t.Context(), "api://")
		if err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("unknown URL part rejected", func(t *testing.T) {
		r := newResolver(Config{APIEndpointTemplate: "https://${api}.example.com"}, nil, options{})

		_, err := r.resolve(t.Context(), "api://repo/sub")
		if err == nil {
			t.Fatal("expected error, got nil")
		}

		if !strings.Contains(err.Error(), "unknown URL part") {
			t.Errorf("got %v, want unknown URL part error", err)
		}
	})

	t.Run("multiple slashes rejected", func(t *testing.T) {
		r := newResolver(Config{APIEndpointTemplate: "x"}, nil, options{})

		_, err := r.resolve(t.Context(), "api://repo/host/extra")
		if err == nil {
			t.Fatal("expected error, got nil")
		}
	})

	t.Run("URL parts extracted from resolved template", func(t *testing.T) {
		cfg := Config{
			APIEndpointTemplate: "https://user:pw@${api}.api.example.com:8443/v1/things?q=1#frag",
		}

		r := newResolver(cfg, nil, options{})

		cases := map[string]string{
			"api://repository/scheme":   "https",
			"api://repository/host":     "repository.api.example.com:8443",
			"api://repository/hostname": "repository.api.example.com",
			"api://repository/port":     "8443",
			"api://repository/path":     "/v1/things",
			"api://repository/user":     "user",
			"api://repository/password": "pw",
			"api://repository/query":    "q=1",
			"api://repository/fragment": "frag",
		}

		for ref, want := range cases {
			got, err := r.resolve(t.Context(), ref)
			if err != nil {
				t.Errorf("resolve %q: %v", ref, err)
				continue
			}

			if got != want {
				t.Errorf("resolve %q: got %q, want %q", ref, got, want)
			}
		}
	})

	t.Run("URL parts extracted from per-API override", func(t *testing.T) {
		cfg := Config{
			APIEndpointTemplate: "https://${api}.example.com",
			APIEndpoints:        map[string]string{"repository": "http://localhost:1080/prefix"},
		}

		r := newResolver(cfg, nil, options{})

		got, err := r.resolve(t.Context(), "api://repository/host")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		if got != "localhost:1080" {
			t.Errorf("got %q, want %q", got, "localhost:1080")
		}
	})

	t.Run("nested api ref hits recursion limit", func(t *testing.T) {
		// Template that refers back to itself via a different name; with no
		// override this will recurse until apiDepth >= 8.
		cfg := Config{
			APIEndpointTemplate: "{{api://${api}-next}}",
		}

		r := newResolver(cfg, nil, options{})

		_, err := r.resolve(t.Context(), "api://a")
		if err == nil {
			t.Fatal("expected recursion error, got nil")
		}

		if !strings.Contains(err.Error(), "recursion limit") {
			t.Errorf("got %v, want a recursion-limit error", err)
		}
	})

	t.Run("nested api ref resolves through override at the bottom", func(t *testing.T) {
		// 'outer' template references {{api://inner}}; inner is overridden.
		cfg := Config{
			APIEndpointTemplate: "wrap({{api://inner}})",
			APIEndpoints:        map[string]string{"inner": "https://inner.example"},
		}

		r := newResolver(cfg, nil, options{})

		got, err := r.resolve(t.Context(), "api://outer")
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}

		want := "wrap(https://inner.example)"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestResolveBarePath(t *testing.T) {
	r := newResolver(Config{}, nil, options{})

	t.Run("bare path errors with guidance", func(t *testing.T) {
		_, err := r.resolve(t.Context(), "secret/path")
		if err == nil {
			t.Fatal("expected error, got nil")
		}

		want := `secret reference "secret/path" has no recognised scheme; use {{local://secret/path}}, {{vault://...}} or {{api://...}}`
		if err.Error() != want {
			t.Errorf("got %q, want %q", err.Error(), want)
		}
	})

	t.Run("vault prefix passes through", func(t *testing.T) {
		// This will fail for other reasons (no vault), but should not
		// trigger the unrecognised-scheme error.
		_, err := r.resolve(t.Context(), "vault://mount/path.field")
		if err == nil {
			return
		}

		if strings.Contains(err.Error(), "no recognised scheme") {
			t.Errorf("vault:// ref should not trigger scheme error: %v", err)
		}
	})
}
