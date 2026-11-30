package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/uhryniuk/dropzone/internal/util"
	"gopkg.in/yaml.v3"
)

// Default registry seed applied on first run when no config file exists.
//
// The default seed is dz-smoke: THIS project's own signed fixture image
// (ghcr.io/uhryniuk/dz-smoke — dropzone itself, scratch base, static
// binary), signed keylessly by this repo's CI. It proves the whole
// verified-install pipeline on first run with zero third-party
// dependencies — historically this seed pointed at Chainguard's public
// catalog, but Chainguard gated their Docker Hub mirrors and cgr.dev
// free tier behind authentication (discovered by the postsubmit smoke,
// Nov 2025), which broke the anonymous first-run experience for
// everyone. chainguard stays configured below for users with a
// chainctl login; users who want the full catalog can also flip
// default_registry or add their own registries.
//
// The fixture policy pins this repo's GitHub Actions signing identity,
// so `dz install dz-smoke` is a true end-to-end policy-verification
// demonstration: you're verifying a signature made by exactly the CI
// that built the tool you're running.
const (
	fixtureName          = "dz-smoke"
	fixtureURL           = "ghcr.io/uhryniuk"
	fixtureIssuer        = "https://token.actions.githubusercontent.com"
	fixtureIdentityRegex = "^https://github\\.com/uhryniuk/dropzone/"

	chainguardName          = "chainguard"
	chainguardURL           = "docker.io/chainguard"
	chainguardIssuer        = "https://token.actions.githubusercontent.com"
	chainguardIdentityRegex = "https://github.com/chainguard-images/images/.*"
)

// CosignPolicy pins the Sigstore signer for a registry.
//
// Both fields are required for verification to succeed. A registry with a nil
// CosignPolicy has no trust root configured; installs from it will require
// the user to pass --allow-unsigned per docs/features/attestation_and_verification.md.
type CosignPolicy struct {
	Issuer        string `yaml:"issuer"`
	IdentityRegex string `yaml:"identity_regex"`
}

// RegistryConfig is the persisted form of a configured registry.
//
// Enabled/Priority are *bool/*int so that absence (pre-#47 configs, or
// hand-written yaml) means the documented default rather than the zero
// value: Enabled nil = enabled, Priority nil = defaulted to 100+index by
// NormalizePriorities at load. Design: docs/design/registry-and-discovery.md §3.
type RegistryConfig struct {
	Name         string        `yaml:"name"`
	URL          string        `yaml:"url"`
	CosignPolicy *CosignPolicy `yaml:"cosign_policy,omitempty"`
	Enabled      *bool         `yaml:"enabled,omitempty"`
	Priority     *int          `yaml:"priority,omitempty"`
}

// IsEnabled reports whether this registry participates in sweeps (search,
// status, sync). Nil (absent from yaml) means enabled. Disabling is a soft
// state: explicit installs against a disabled registry still work (§3).
func (r *RegistryConfig) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// PriorityOrDefault returns the effective sweep priority. Callers should
// prefer a normalized config (NormalizePriorities) where Priority is always
// set; this covers raw reads.
func (r *RegistryConfig) PriorityOrDefault(idx int) int {
	if r.Priority != nil {
		return *r.Priority
	}
	return 100 + idx
}

// Config is the global dropzone configuration.
type Config struct {
	LocalStorePath  string           `yaml:"local_store_path"`
	DefaultRegistry string           `yaml:"default_registry"`
	Registries      []RegistryConfig `yaml:"registries"`

	// Retention controls how many digest directories are kept per
	// package after a successful install/update:
	//   "" / "keep_previous" (default): current + the most recent prior
	//       digest dir (rollback stays available; older dirs pruned).
	//   "keep_all": never prune (accumulates disk usage).
	Retention string `yaml:"retention,omitempty"`

	// PassthroughMode gates the apple-container transport for
	// linux-only images on darwin (#56): "" / "ask" (confirm per
	// install), "always", "never". Design:
	// docs/design/apple-container-execution.md §7.2.
	PassthroughMode string `yaml:"passthrough_mode,omitempty"`

	// AlwaysAllowUnsigned, when true, behaves as if every `dz install`
	// invocation passed `--allow-unsigned`. Lets users opt out of the
	// per-install flag when they're knowingly running against
	// unsigned-by-design registries (a local registry:2, an internal
	// mirror that hasn't been signed yet, a personal Docker Hub
	// account). Off by default. Setting this does not bypass
	// verification failures on registries that DO have a policy; failed
	// verification of a policy-signed image is still a hard stop.
	AlwaysAllowUnsigned bool `yaml:"always_allow_unsigned,omitempty"`

	mu sync.RWMutex
}

// DefaultConfig returns a configuration with the chainguard registry
// pre-seeded and the local store rooted at ~/.dropzone.
func DefaultConfig() (*Config, error) {
	home, err := util.GetHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to determine home directory: %w", err)
	}
	return &Config{
		LocalStorePath:  filepath.Join(home, ".dropzone"),
		DefaultRegistry: fixtureName,
		Registries: []RegistryConfig{
			{
				Name: fixtureName,
				URL:  fixtureURL,
				CosignPolicy: &CosignPolicy{
					Issuer:        fixtureIssuer,
					IdentityRegex: fixtureIdentityRegex,
				},
			},
			{
				// Documented for users with a chainctl login; the
				// Docker Hub mirror now requires authentication.
				Name: chainguardName,
				URL:  chainguardURL,
				CosignPolicy: &CosignPolicy{
					Issuer:        chainguardIssuer,
					IdentityRegex: chainguardIdentityRegex,
				},
			},
		},
	}, nil
}

// Load reads configuration from path; returns defaults when the file is
// absent. Existing files missing a LocalStorePath or DefaultRegistry are
// filled in from the defaults so older configs stay loadable.
func Load(path string) (*Config, error) {
	if !util.FileExists(path) {
		return DefaultConfig()
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	cfg := &Config{}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	cfg.NormalizePriorities()

	if defaults, err := DefaultConfig(); err == nil {
		if cfg.LocalStorePath == "" {
			cfg.LocalStorePath = defaults.LocalStorePath
		}
		// Pre-pivot configs (and hand-emptied configs) carry no
		// registries. Backfill the seeded chainguard entry so dz install
		// works without a manual edit. A user who explicitly wants a
		// no-chainguard setup can put any other registry in place; once
		// the list is non-empty we leave it alone.
		if len(cfg.Registries) == 0 {
			cfg.Registries = defaults.Registries
			if cfg.DefaultRegistry == "" {
				cfg.DefaultRegistry = defaults.DefaultRegistry
			}
		} else if cfg.DefaultRegistry == "" {
			cfg.DefaultRegistry = cfg.Registries[0].Name
		}
	}

	return cfg, nil
}

// Save writes the current configuration to path.
func (c *Config) Save(path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	data, err := yaml.Marshal(c)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}
	if err := util.CreateDirIfNotExist(filepath.Dir(path)); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	return nil
}

// FindRegistry returns the registry entry with the given name, or false.
// NormalizePriorities assigns default sweep priorities (100 + insertion
// index) to every entry without an explicit one. Called at load so that
// pre-#47 configs and hand-written yaml get the documented defaults; the
// slice order remains the tie-break, so removing an entry never renumbers
// the others (§3: "stable on removal").
func (c *Config) NormalizePriorities() {
	for i := range c.Registries {
		if c.Registries[i].Priority == nil {
			p := 100 + i
			c.Registries[i].Priority = &p
		}
	}
}

// SweepOrder returns enabled registries sorted by priority, keeping slice
// order as a stable tie-break. Disabled entries are excluded — sweeps
// (search, status, sync) iterate this; explicit installs bypass it.
func (c *Config) SweepOrder() []RegistryConfig {
	ordered := make([]RegistryConfig, 0, len(c.Registries))
	for _, r := range c.Registries {
		if r.IsEnabled() {
			ordered = append(ordered, r)
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].PriorityOrDefault(i) < ordered[j].PriorityOrDefault(j)
	})
	return ordered
}

func (c *Config) FindRegistry(name string) (*RegistryConfig, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for i := range c.Registries {
		if c.Registries[i].Name == name {
			return &c.Registries[i], true
		}
	}
	return nil, false
}

// UpsertRegistry adds or replaces a registry entry by name.
func (c *Config) UpsertRegistry(r RegistryConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.Registries {
		if c.Registries[i].Name == r.Name {
			c.Registries[i] = r
			return
		}
	}
	c.Registries = append(c.Registries, r)
}

// RemoveRegistry drops a registry entry by name. Returns false if absent.
func (c *Config) RemoveRegistry(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.Registries {
		if c.Registries[i].Name == name {
			c.Registries = append(c.Registries[:i], c.Registries[i+1:]...)
			return true
		}
	}
	return false
}
