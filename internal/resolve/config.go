package resolve

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Config is ttrun's global configuration, with the active profile's
// overrides merged in once it has been loaded for an env file.
type Config struct {
	DefaultVaultAddr    string `json:"default_vault_addr,omitempty"`
	Cache               bool   `json:"cache,omitempty"`
	Remote              string `json:"remote,omitempty"`
	Listen              string `json:"listen,omitempty"`
	APIEndpointTemplate string `json:"api_endpoint_template,omitempty"`

	// APIEndpoints is the merged profile-scoped map of api name → override
	// URL. It is populated from the active profile during
	// loadEffectiveConfig and never serialised to the global config file.
	APIEndpoints map[string]string `json:"-"`
}

// ConfigPath is the configuration file in dir.
func ConfigPath(dir string) string {
	return filepath.Join(dir, "config.json")
}

// LoadConfig reads the global configuration. A missing file is an empty
// configuration.
func LoadConfig(dir string) (Config, error) {
	if dir == "" {
		return Config{}, nil
	}

	data, err := os.ReadFile(ConfigPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, nil
	}

	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}

	var cfg Config

	err = json.Unmarshal(data, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}

	return cfg, nil
}

// SaveConfig writes the global configuration.
func SaveConfig(dir string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	err = os.MkdirAll(dir, 0o700)
	if err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}

	err = os.WriteFile(ConfigPath(dir), append(data, '\n'), 0o600)
	if err != nil {
		return fmt.Errorf("write config: %w", err)
	}

	return nil
}

// Profile is a named set of variables and configuration overrides.
type Profile struct {
	Config    ProfileConfig     `json:"config,omitzero"   yaml:"config,omitempty"`
	Variables map[string]string `json:"variables,omitempty" yaml:"variables,omitempty"`
}

// ProfileConfig is the configuration a profile overrides.
type ProfileConfig struct {
	VaultAddr           string            `json:"vault_addr,omitempty"            yaml:"vault_addr,omitempty"`
	Cache               *bool             `json:"cache,omitempty"                 yaml:"cache,omitempty"`
	APIEndpointTemplate string            `json:"api_endpoint_template,omitempty" yaml:"api_endpoint_template,omitempty"`
	APIEndpoints        map[string]string `json:"api_endpoints,omitempty"         yaml:"api_endpoints,omitempty"`
}

// ProfilesPath is the profiles file in dir.
func ProfilesPath(dir string) string {
	return filepath.Join(dir, "profiles.yaml")
}

// LoadProfiles reads the profiles file. A missing file holds no profiles.
func LoadProfiles(dir string) (map[string]Profile, error) {
	if dir == "" {
		return make(map[string]Profile), nil
	}

	data, err := os.ReadFile(ProfilesPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return make(map[string]Profile), nil
	}

	if err != nil {
		return nil, fmt.Errorf("read profiles: %w", err)
	}

	var profiles map[string]Profile

	err = yaml.Unmarshal(data, &profiles)
	if err != nil {
		return nil, fmt.Errorf("parse profiles: %w", err)
	}

	if profiles == nil {
		profiles = make(map[string]Profile)
	}

	return profiles, nil
}

// SaveProfiles writes the profiles file.
func SaveProfiles(dir string, profiles map[string]Profile) error {
	data, err := yaml.Marshal(profiles)
	if err != nil {
		return fmt.Errorf("marshal profiles: %w", err)
	}

	err = os.MkdirAll(dir, 0o700)
	if err != nil {
		return fmt.Errorf("create profiles directory: %w", err)
	}

	err = os.WriteFile(ProfilesPath(dir), data, 0o600)
	if err != nil {
		return fmt.Errorf("write profiles: %w", err)
	}

	return nil
}

func mergeProfileConfig(base Config, p Profile) Config {
	if p.Config.VaultAddr != "" {
		base.DefaultVaultAddr = p.Config.VaultAddr
	}

	if p.Config.Cache != nil {
		base.Cache = *p.Config.Cache
	}

	if p.Config.APIEndpointTemplate != "" {
		base.APIEndpointTemplate = p.Config.APIEndpointTemplate
	}

	if len(p.Config.APIEndpoints) > 0 {
		base.APIEndpoints = make(map[string]string, len(p.Config.APIEndpoints))
		for k, v := range p.Config.APIEndpoints {
			base.APIEndpoints[k] = v
		}
	}

	return base
}

// resolveProfile determines the active profile from CLI flag, TTRUN_PROFILE
// env var, and front matter (in that priority order). The warning is set
// when an external source overrides the front matter profile.
func resolveProfile(flagProfile, envProfile, frontMatterProfile string) (string, string) {

	if flagProfile != "" {
		if frontMatterProfile != "" && flagProfile != frontMatterProfile {
			return flagProfile, fmt.Sprintf("--profile %q overrides env file profile %q",
				flagProfile, frontMatterProfile)
		}

		return flagProfile, ""
	}

	if envProfile != "" {
		if frontMatterProfile != "" && envProfile != frontMatterProfile {
			return envProfile, fmt.Sprintf("TTRUN_PROFILE=%q overrides env file profile %q",
				envProfile, frontMatterProfile)
		}

		return envProfile, ""
	}

	return frontMatterProfile, ""
}

func loadEffectiveConfig(dir, profileName string) (Config, map[string]string, error) {
	cfg, err := LoadConfig(dir)
	if err != nil {
		return Config{}, nil, err
	}

	if profileName == "" {
		return cfg, nil, nil
	}

	profiles, err := LoadProfiles(dir)
	if err != nil {
		return Config{}, nil, err
	}

	p, ok := profiles[profileName]
	if !ok {
		return Config{}, nil, fmt.Errorf("unknown profile %q", profileName)
	}

	cfg = mergeProfileConfig(cfg, p)

	vars := p.Variables
	if vars == nil {
		vars = make(map[string]string)
	}

	return cfg, vars, nil
}
