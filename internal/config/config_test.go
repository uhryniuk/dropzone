package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression for the Nov 2025 P0 found by the postsubmit smoke: the
// chainguard seed's anonymous pulls died (Hub mirrors + cgr.dev free
// tier both auth-gated). The default seed is now the project's own
// signed fixture; chainguard stays as a documented non-default entry.
func TestDefaultConfigSeedsFixture(t *testing.T) {
	cfg, err := DefaultConfig()
	if err != nil {
		t.Fatalf("DefaultConfig: %v", err)
	}
	if cfg.DefaultRegistry != "dz-smoke" {
		t.Errorf("default registry: got %q, want dz-smoke", cfg.DefaultRegistry)
	}
	if len(cfg.Registries) != 2 {
		t.Fatalf("expected 2 seeded registries (dz-smoke, chainguard), got %+v", cfg.Registries)
	}
	fixture := cfg.Registries[0]
	if fixture.Name != "dz-smoke" || fixture.URL != "ghcr.io/uhryniuk" {
		t.Fatalf("fixture entry: %+v", fixture)
	}
	if fixture.CosignPolicy == nil || fixture.CosignPolicy.Issuer == "" || fixture.CosignPolicy.IdentityRegex == "" {
		t.Fatal("dz-smoke registry must have a complete cosign policy")
	}
	chainguard := cfg.Registries[1]
	if chainguard.Name != "chainguard" || chainguard.CosignPolicy == nil {
		t.Fatalf("chainguard entry must stay configured with a policy: %+v", chainguard)
	}
}

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "does-not-exist.yaml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DefaultRegistry != "dz-smoke" {
		t.Errorf("want dz-smoke default when file missing, got %q", cfg.DefaultRegistry)
	}
}

func TestSaveLoadRoundTripPreservesRegistries(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "config.yaml")

	cfg, _ := DefaultConfig()
	cfg.UpsertRegistry(RegistryConfig{
		Name: "mycorp",
		URL:  "registry.mycorp.example/signed",
		CosignPolicy: &CosignPolicy{
			Issuer:        "https://accounts.google.com",
			IdentityRegex: ".*@mycorp.example",
		},
	})

	if err := cfg.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// defaults seed 2 (dz-smoke, chainguard) + the mycorp upsert = 3
	if len(loaded.Registries) != 3 {
		t.Fatalf("round-trip registry count: got %d, want 3", len(loaded.Registries))
	}
	found, ok := loaded.FindRegistry("mycorp")
	if !ok {
		t.Fatal("mycorp registry not found after round-trip")
	}
	if found.CosignPolicy == nil || found.CosignPolicy.Issuer != "https://accounts.google.com" {
		t.Errorf("cosign policy not preserved: %+v", found.CosignPolicy)
	}
}

func TestUpsertAndRemoveRegistry(t *testing.T) {
	cfg, _ := DefaultConfig()

	cfg.UpsertRegistry(RegistryConfig{Name: "a", URL: "a.example"})
	cfg.UpsertRegistry(RegistryConfig{Name: "a", URL: "a.example/v2"})

	// defaults seed 2; upserting "a" twice adds one entry -> 3
	if len(cfg.Registries) != 3 {
		t.Fatalf("upsert should replace in place, got %d entries", len(cfg.Registries))
	}
	a, _ := cfg.FindRegistry("a")
	if a.URL != "a.example/v2" {
		t.Errorf("upsert did not replace: url=%q", a.URL)
	}

	if !cfg.RemoveRegistry("a") {
		t.Error("RemoveRegistry returned false for existing registry")
	}
	if cfg.RemoveRegistry("a") {
		t.Error("RemoveRegistry returned true for already-removed registry")
	}
}

func TestLoadMalformedYAMLFails(t *testing.T) {
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "bad.yaml")
	if err := os.WriteFile(path, []byte("invalid: yaml: content: :"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := Load(path); err == nil {
		t.Error("expected parse error for malformed YAML")
	}
}

func TestAlwaysAllowUnsignedRoundTrip(t *testing.T) {
	// always_allow_unsigned defaults to false (the safe default), and
	// round-trips through save/load when set. The CLI consults this
	// flag to decide whether to skip verification on registries with
	// no cosign policy without requiring --allow-unsigned every time.
	cfg, _ := DefaultConfig()
	if cfg.AlwaysAllowUnsigned {
		t.Error("default should be AlwaysAllowUnsigned=false")
	}

	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "config.yaml")
	cfg.AlwaysAllowUnsigned = true
	if err := cfg.Save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.AlwaysAllowUnsigned {
		t.Error("AlwaysAllowUnsigned did not survive round-trip")
	}
}

func TestLoadFillsMissingDefaultRegistryFromFirstEntry(t *testing.T) {
	// Simulates an older/hand-edited config without default_registry.
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "config.yaml")
	yaml := `local_store_path: /tmp/x
registries:
  - name: alpha
    url: alpha.example
  - name: beta
    url: beta.example
`
	if err := os.WriteFile(path, []byte(yaml), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DefaultRegistry != "alpha" {
		t.Errorf("expected default to backfill from first entry, got %q", cfg.DefaultRegistry)
	}
}

func TestLoadBackfillsSeededRegistryWhenFileHasNone(t *testing.T) {
	// A config from before the registry schema landed (only
	// local_store_path) — or a hand-emptied config — must still produce
	// a usable Config with the seeded registries restored. Without this,
	// `dz install jq` fails with "no default registry configured" and
	// the user has to delete the file or hand-edit it.
	tmpDir := t.TempDir()
	path := filepath.Join(tmpDir, "config.yaml")
	if err := os.WriteFile(path, []byte("local_store_path: /tmp/x\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.DefaultRegistry != "dz-smoke" {
		t.Errorf("default registry: got %q, want dz-smoke (backfilled)", cfg.DefaultRegistry)
	}
	if len(cfg.Registries) != 2 || cfg.Registries[0].Name != "dz-smoke" {
		t.Errorf("registries: got %+v, want dz-smoke seed first", cfg.Registries)
	}
	if cfg.Registries[0].CosignPolicy == nil {
		t.Error("backfilled chainguard entry should carry its cosign policy")
	}
}

// --- #47: enable/priority schema round-trip + migration ---

func TestConfigRoundTripEnabledPriority(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	disabled := false
	pri := 42
	orig := &Config{
		LocalStorePath:  dir,
		DefaultRegistry: "greata",
		Registries: []RegistryConfig{
			{Name: "greata", URL: "git.greatape.dev/dilly", Enabled: &disabled, Priority: &pri},
			{Name: "main", URL: "ghcr.io/org"}, // nil enabled → enabled; nil priority → defaulted
		},
	}
	if err := orig.Save(path); err != nil {
		t.Fatalf("Save: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Registries[0].IsEnabled() {
		t.Errorf("greata IsEnabled: got true, want false")
	}
	if p := cfg.Registries[0].PriorityOrDefault(0); p != 42 {
		t.Errorf("greata priority: got %d, want 42", p)
	}
	if !cfg.Registries[1].IsEnabled() {
		t.Errorf("main IsEnabled: got false, want true (nil = enabled)")
	}
	if p := cfg.Registries[1].PriorityOrDefault(1); p != 101 {
		t.Errorf("main priority: got %d, want 101 (100+idx default)", p)
	}
}

func TestLegacyConfigMigrates(t *testing.T) {
	// A pre-#47 config: no enabled/priority keys anywhere.
	legacy := `
local_store_path: /tmp/dz
default_registry: old
registries:
  - name: old
    url: ghcr.io/old
`
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatalf("write legacy: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load legacy: %v", err)
	}
	if !cfg.Registries[0].IsEnabled() {
		t.Errorf("legacy entry IsEnabled: got false, want true (migration default)")
	}
	if p := cfg.Registries[0].PriorityOrDefault(0); p != 100 {
		t.Errorf("legacy priority: got %d, want 100", p)
	}
	if ordered := cfg.SweepOrder(); len(ordered) != 1 {
		t.Errorf("SweepOrder: got %d, want 1", len(ordered))
	}
}
