// Package manifest implements the declarative state store: dz.yaml
// (desired state, hand-editable) and dz.lock.yaml (resolved state,
// generated). Normative schema: DESIGN.md §4 / issue #14.
//
// Rules (all enforced here):
//   - strict parsing: unknown fields error (schema drift is loud)
//   - duplicate package keys error (name collisions are explicit, #4)
//   - exactly one of tag/digest per package (floating vs hard pin)
//   - schema_version must be present and known (reject > 1)
//   - only the "binary" materializer type is accepted in v1 (rule-of-two
//     guardrail: the seam exists, generic machinery does not)
//   - writes are atomic (tmp + rename in the same directory)
//   - round-trip stability: Load→Save produces stable output; unrelated
//     entries are never rewritten
//
// This package is a pure store layer — no CLI wiring. The reconciler
// (#15) is its only intended consumer.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"
)

// CurrentSchemaVersion is the only accepted manifest schema version.
const CurrentSchemaVersion = 1

// Canonical file names.
const (
	ManifestFile = "dz.yaml"
	LockFile     = "dz.lock.yaml"
)

// MaterializerBinary is the only materializer type in v1 (rule-of-two
// guardrail, DESIGN.md §3.7).
const MaterializerBinary = "binary"

// DefaultRequireSigned is the default value of PackageSpec.RequireSigned.
const DefaultRequireSigned = true

// Manifest is dz.yaml — the desired state.
type Manifest struct {
	SchemaVersion int                    `yaml:"schema_version"`
	Packages      map[string]PackageSpec `yaml:"packages"`
}

// PackageSpec is one manifest entry. Key of the Packages map = wrapper
// name (the PATH name).
type PackageSpec struct {
	// Type selects the materializer. Empty means binary. Any other
	// value errors in v1 — the seam is reserved, not generic.
	Type string `yaml:"type,omitempty"`
	// Source is the image reference (registry/image[/path]); opaque at
	// this layer — the registry manager interprets it.
	Source string `yaml:"source"`
	// Tag (floating) and Digest (hard pin) are mutually exclusive;
	// exactly one must be set.
	Tag    string `yaml:"tag,omitempty"`
	Digest string `yaml:"digest,omitempty"`
	// RequireSigned: nil means default (true). Recorded as audit trail.
	RequireSigned *bool `yaml:"require_signed,omitempty"`
	// As is an explicit alias when the source basename ≠ the key;
	// never auto-derived.
	As string `yaml:"as,omitempty"`
}

// IsSignedRequired reports the effective require_signed value.
func (p PackageSpec) IsSignedRequired() bool {
	return p.RequireSigned == nil || *p.RequireSigned
}

// EffectiveType reports the materializer type, applying the binary
// default.
func (p PackageSpec) EffectiveType() string {
	if p.Type == "" {
		return MaterializerBinary
	}
	return p.Type
}

// Lock is dz.lock.yaml — the resolved state (generated, host-local:
// ChildDigest is platform-specific).
type Lock struct {
	Entries map[string]LockEntry `yaml:"entries"`
}

// LockEntry records what a package's manifest entry resolved to when it
// was last materialized.
type LockEntry struct {
	IndexDigest string    `yaml:"index_digest"`
	ChildDigest string    `yaml:"child_digest"`
	Platform    string    `yaml:"platform"`
	VerifiedBy  string    `yaml:"verified_by"` // empty ⇒ unsigned install
	InstalledAt time.Time `yaml:"installed_at"`
}

// --- parse ---

// LoadManifest reads and validates a dz.yaml.
func LoadManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseManifest(data)
}

// ParseManifest parses dz.yaml content strictly.
func ParseManifest(data []byte) (*Manifest, error) {
	m, err := decodeStrict[Manifest](data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", ManifestFile, err)
	}
	return m, nil
}

// Validate enforces the normative schema rules beyond YAML structure.
func (m *Manifest) Validate() error {
	if m.SchemaVersion == 0 {
		return errors.New("schema_version is required")
	}
	if m.SchemaVersion > CurrentSchemaVersion {
		return fmt.Errorf("schema_version %d is newer than this dropzone understands (max %d) — upgrade dz",
			m.SchemaVersion, CurrentSchemaVersion)
	}
	if m.SchemaVersion < 0 {
		return fmt.Errorf("invalid schema_version %d", m.SchemaVersion)
	}
	for name, spec := range m.Packages {
		if spec.Source == "" {
			return fmt.Errorf("package %q: source is required", name)
		}
		switch {
		case spec.Tag != "" && spec.Digest != "":
			return fmt.Errorf("package %q: tag and digest are mutually exclusive (floating tag OR hard pin, not both)", name)
		case spec.Tag == "" && spec.Digest == "":
			return fmt.Errorf("package %q: exactly one of tag or digest is required", name)
		}
		if spec.Digest != "" && !isDigest(spec.Digest) {
			return fmt.Errorf("package %q: digest must be of the form sha256:<hex>", name)
		}
		if t := spec.EffectiveType(); t != MaterializerBinary {
			return fmt.Errorf("package %q: unknown materializer type %q (only %q exists in v1)", name, spec.Type, MaterializerBinary)
		}
	}
	return nil
}

// decodeStrict YAML-decodes with KnownFields (unknown keys error) and
// duplicate-key detection. yaml.v3 decodes into maps before KnownFields
// can object, so duplicates are checked on the raw node tree first.
func decodeStrict[T any](data []byte) (*T, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if !root.IsZero() {
		if err := checkDuplicateKeys(&root); err != nil {
			return nil, err
		}
	}
	var out T
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&out); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return &out, nil
}

// checkDuplicateKeys walks every mapping node and errors when a key
// appears twice. This makes name collisions explicit (#4) rather than
// last-write-wins.
func checkDuplicateKeys(node *yaml.Node) error {
	switch node.Kind {
	case yaml.MappingNode:
		seen := make(map[string]bool, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			if seen[key] {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = true
			if err := checkDuplicateKeys(node.Content[i+1]); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if err := checkDuplicateKeys(item); err != nil {
				return err
			}
		}
	}
	return nil
}

func isDigest(s string) bool {
	const p = "sha256:"
	if len(s) != len(p)+64 || s[:len(p)] != p {
		return false
	}
	for _, c := range s[len(p):] {
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return false
		}
	}
	return true
}

// --- serialize ---

// MarshalManifest renders canonical dz.yaml bytes: packages sorted by
// key (stable output — no churn between saves), defaults omitted.
func MarshalManifest(m *Manifest) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return marshalSorted(m, true)
}

// LoadLock reads dz.lock.yaml.
func LoadLock(path string) (*Lock, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseLock(data)
}

// ParseLock parses dz.lock.yaml content strictly.
func ParseLock(data []byte) (*Lock, error) {
	l, err := decodeStrict[Lock](data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", LockFile, err)
	}
	if l.Entries == nil {
		l.Entries = map[string]LockEntry{}
	}
	return l, nil
}

// MarshalLock renders canonical dz.lock.yaml bytes (sorted keys).
func MarshalLock(l *Lock) ([]byte, error) {
	if l.Entries == nil {
		l.Entries = map[string]LockEntry{}
	}
	return marshalSorted(l, false)
}

// marshalSorted serializes v with top-level map keys sorted. yaml.v3
// sorts map keys on marshal, but we go through an ordered node tree to
// keep the guarantee independent of library behavior.
func marshalSorted(v any, manifest bool) ([]byte, error) {
	node, err := toNode(v)
	if err != nil {
		return nil, err
	}
	sortNode(node)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func toNode(v any) (*yaml.Node, error) {
	data, err := yaml.Marshal(v)
	if err != nil {
		return nil, err
	}
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		return nil, err
	}
	// Unmarshal into a Node wraps the document in a DocumentNode.
	if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		return node.Content[0], nil
	}
	return &node, nil
}

// sortNode recursively sorts mapping entries by key.
func sortNode(node *yaml.Node) {
	switch node.Kind {
	case yaml.DocumentNode:
		for _, c := range node.Content {
			sortNode(c)
		}
	case yaml.MappingNode:
		type kv struct{ k, v *yaml.Node }
		pairs := make([]kv, 0, len(node.Content)/2)
		for i := 0; i+1 < len(node.Content); i += 2 {
			pairs = append(pairs, kv{node.Content[i], node.Content[i+1]})
			sortNode(node.Content[i+1])
		}
		// insertion sort keeps it simple and stable for the tiny maps here
		for i := 1; i < len(pairs); i++ {
			for j := i; j > 0 && pairs[j].k.Value < pairs[j-1].k.Value; j-- {
				pairs[j], pairs[j-1] = pairs[j-1], pairs[j]
			}
		}
		for i, p := range pairs {
			node.Content[2*i], node.Content[2*i+1] = p.k, p.v
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			sortNode(item)
		}
	}
}

// --- atomic writes ---

// renameFn is indirected for crash-simulation tests.
var renameFn = os.Rename

// SaveManifest atomically writes dz.yaml.
func SaveManifest(path string, m *Manifest) error {
	data, err := MarshalManifest(m)
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

// SaveLock atomically writes dz.lock.yaml.
func SaveLock(path string, l *Lock) error {
	data, err := MarshalLock(l)
	if err != nil {
		return err
	}
	return atomicWrite(path, data)
}

// atomicWrite writes data to a temp file in the target's directory and
// renames it over the target — a crash between the two leaves the
// original intact and at worst an orphaned tmp file behind.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".dz-*")
	if err != nil {
		return fmt.Errorf("atomic write: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("atomic write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("atomic write: %w", err)
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		cleanup()
		return fmt.Errorf("atomic write: %w", err)
	}
	if err := renameFn(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("atomic write: %w", err)
	}
	return nil
}
