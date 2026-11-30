package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- helpers ---

func mustParseManifest(t *testing.T, data string) *Manifest {
	t.Helper()
	m, err := ParseManifest([]byte(data))
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	return m
}

// --- schema: happy path ---

func TestParseManifestNormativeExample(t *testing.T) {
	// Field-for-field the normative schema from #14 / DESIGN.md §4.
	m := mustParseManifest(t, `
schema_version: 1
packages:
  jq:
    type: binary
    source: chainguard/jq
    tag: latest
    require_signed: true
  tool:
    source: ghcr:myorg/tool
    tag: v1.2.3
    as: tool
`)
	if m.SchemaVersion != 1 {
		t.Errorf("SchemaVersion: %d", m.SchemaVersion)
	}
	if len(m.Packages) != 2 {
		t.Fatalf("packages: %d entries", len(m.Packages))
	}
	jq := m.Packages["jq"]
	if jq.Source != "chainguard/jq" || jq.Tag != "latest" || jq.EffectiveType() != "binary" {
		t.Errorf("jq spec wrong: %+v", jq)
	}
	if !jq.IsSignedRequired() {
		t.Errorf("jq require_signed: got false")
	}
	tool := m.Packages["tool"]
	if tool.As != "tool" || tool.Tag != "v1.2.3" {
		t.Errorf("tool spec wrong: %+v", tool)
	}
}

func TestDefaultsOmittedFields(t *testing.T) {
	m := mustParseManifest(t, `
schema_version: 1
packages:
  jq:
    source: chainguard/jq
    tag: latest
`)
	p := m.Packages["jq"]
	if p.EffectiveType() != MaterializerBinary {
		t.Errorf("type default: got %q, want binary", p.EffectiveType())
	}
	if !p.IsSignedRequired() {
		t.Errorf("require_signed default: got false, want true")
	}
}

// --- validation: the loud-failure rules ---

func TestUnknownFieldErrors(t *testing.T) {
	_, err := ParseManifest([]byte(`
schema_version: 1
packages:
  jq:
    source: chainguard/jq
    tag: latest
    unknown_thing: 1
`))
	if err == nil || !strings.Contains(err.Error(), "unknown_thing") {
		t.Errorf("unknown field: want loud error naming the field, got %v", err)
	}
}

func TestDuplicatePackageKeyErrors(t *testing.T) {
	_, err := ParseManifest([]byte(`
schema_version: 1
packages:
  jq:
    source: chainguard/jq
    tag: latest
  jq:
    source: chainguard/yq
    tag: latest
`))
	if err == nil {
		t.Errorf("dup key: want explicit error, got nil")
	} else if !strings.Contains(err.Error(), "duplicate") && !strings.Contains(err.Error(), "already defined") {
		t.Errorf("dup key: want explicit error, got %v", err)
	}
}

func TestTagDigestMutualExclusion(t *testing.T) {
	_, err := ParseManifest([]byte(`
schema_version: 1
packages:
  jq:
    source: chainguard/jq
    tag: latest
    digest: sha256:` + strings.Repeat("ab", 32) + `
`))
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Errorf("tag+digest: want error, got %v", err)
	}
	// Neither is also an error.
	_, err = ParseManifest([]byte(`
schema_version: 1
packages:
  jq:
    source: chainguard/jq
`))
	if err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Errorf("neither tag nor digest: want error, got %v", err)
	}
}

func TestDigestFormatValidated(t *testing.T) {
	_, err := ParseManifest([]byte(`
schema_version: 1
packages:
  jq:
    source: chainguard/jq
    digest: notadigest
`))
	if err == nil || !strings.Contains(err.Error(), "sha256:<hex>") {
		t.Errorf("bad digest: want error, got %v", err)
	}
}

func TestUnknownMaterializerTypeRejected(t *testing.T) {
	// The rule-of-two guardrail: the seam is reserved, generic machinery
	// does not exist, unknown types are schema errors — not invitations.
	_, err := ParseManifest([]byte(`
schema_version: 1
packages:
  thing:
    source: a/b
    tag: latest
    type: container
`))
	if err == nil || !strings.Contains(err.Error(), "unknown materializer type") {
		t.Errorf("unknown type: want error, got %v", err)
	}
}

func TestSchemaVersionGate(t *testing.T) {
	_, err := ParseManifest([]byte(`
schema_version: 2
packages: {}
`))
	if err == nil || !strings.Contains(err.Error(), "newer than this dropzone understands") {
		t.Errorf("version gate: want future-version error, got %v", err)
	}
	// Absent version is also an error (the field is not optional).
	_, err = ParseManifest([]byte(`
packages:
  jq:
    source: chainguard/jq
    tag: latest
`))
	if err == nil || !strings.Contains(err.Error(), "schema_version is required") {
		t.Errorf("missing version: want error, got %v", err)
	}
}

func TestSourceRequired(t *testing.T) {
	_, err := ParseManifest([]byte(`
schema_version: 1
packages:
  jq:
    tag: latest
`))
	if err == nil || !strings.Contains(err.Error(), "source is required") {
		t.Errorf("missing source: want error, got %v", err)
	}
}

// --- lock ---

func TestLockRoundTrip(t *testing.T) {
	l := &Lock{Entries: map[string]LockEntry{
		"jq": {
			IndexDigest: "sha256:" + strings.Repeat("6f", 32),
			ChildDigest: "sha256:" + strings.Repeat("13", 32),
			Platform:    "linux/arm64",
			VerifiedBy:  "chainguard",
			InstalledAt: time.Date(2026, 11, 28, 19, 0, 0, 0, time.UTC),
		},
	}}
	data, err := MarshalLock(l)
	if err != nil {
		t.Fatalf("MarshalLock: %v", err)
	}
	got, err := ParseLock(data)
	if err != nil {
		t.Fatalf("ParseLock: %v", err)
	}
	e := got.Entries["jq"]
	if e.IndexDigest != l.Entries["jq"].IndexDigest || e.Platform != "linux/arm64" ||
		e.VerifiedBy != "chainguard" || !e.InstalledAt.Equal(l.Entries["jq"].InstalledAt) {
		t.Errorf("round-trip mismatch: %+v", e)
	}
	// Unknown fields in a lock error too.
	_, err = ParseLock([]byte("entries:\n  jq:\n    rogue: true\n"))
	if err == nil {
		t.Errorf("lock unknown field: want error")
	}
}

// --- round-trip stability (hand-edit safety) ---

func TestManifestRoundTripStable(t *testing.T) {
	canonical := `
schema_version: 1
packages:
  crane:
    source: chainguard/crane
    digest: sha256:` + strings.Repeat("cd", 32) + `
    require_signed: false
  jq:
    source: chainguard/jq
    tag: latest
`
	m := mustParseManifest(t, canonical)
	data, err := MarshalManifest(m)
	if err != nil {
		t.Fatalf("MarshalManifest: %v", err)
	}
	m2, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	data2, err := MarshalManifest(m2)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	if string(data) != string(data2) {
		t.Errorf("round-trip unstable:\n--- first ---\n%s\n--- second ---\n%s", data, data2)
	}
}

func TestSaveAddsEntryWithoutRewritingOthers(t *testing.T) {
	// The golden-diff guarantee: adding a package leaves existing
	// entries byte-identical (no churn, no reordering surprises).
	dir := t.TempDir()
	path := filepath.Join(dir, ManifestFile)
	m := &Manifest{SchemaVersion: 1, Packages: map[string]PackageSpec{
		"jq": {Source: "chainguard/jq", Tag: "latest"},
	}}
	if err := SaveManifest(path, m); err != nil {
		t.Fatalf("SaveManifest: %v", err)
	}
	before, _ := os.ReadFile(path)

	m.Packages["crane"] = PackageSpec{Source: "chainguard/crane", Digest: "sha256:" + strings.Repeat("cd", 32)}
	if err := SaveManifest(path, m); err != nil {
		t.Fatalf("SaveManifest add: %v", err)
	}
	after, _ := os.ReadFile(path)

	// The added entry must be the ONLY delta: the jq block stays
	// byte-identical and the file grows by exactly the crane block's
	// two lines — no churn, no reordering of existing content.
	jqBlock := "  jq:\n    source: chainguard/jq\n    tag: latest\n"
	if !strings.Contains(string(before), jqBlock) {
		t.Fatalf("jq block missing in before:\n%s", before)
	}
	if !strings.Contains(string(after), jqBlock) {
		t.Errorf("jq entry churned:\n%s", after)
	}
	if !strings.Contains(string(after), "  crane:\n    digest: sha256:") {
		t.Errorf("crane entry missing:\n%s", after)
	}
	bLines := strings.Count(strings.TrimSpace(string(before)), "\n") + 1
	aLines := strings.Count(strings.TrimSpace(string(after)), "\n") + 1
	if delta := aLines - bLines; delta != 3 { // crane block: key + digest + source
		t.Errorf("diff too large: +%d lines (want exactly the 3 crane lines)\n--- after ---\n%s", delta, after)
	}
}

func TestManifestSortedKeyOrder(t *testing.T) {
	m := &Manifest{SchemaVersion: 1, Packages: map[string]PackageSpec{
		"zebra": {Source: "a/z", Tag: "latest"},
		"apple": {Source: "a/a", Tag: "latest"},
	}}
	data, err := MarshalManifest(m)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Index(string(data), "apple") > strings.Index(string(data), "zebra") {
		t.Errorf("keys not sorted:\n%s", data)
	}
}

// --- atomic writes ---

func TestAtomicWriteOriginalSurvivesRenameFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ManifestFile)
	if err := os.WriteFile(path, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Inject a rename failure: simulate a crash between tmp-write and
	// rename. The original must survive intact; the tmp file must be
	// cleaned up.
	origRename := renameFn
	renameFn = func(_, _ string) error { return os.ErrPermission }
	defer func() { renameFn = origRename }()

	m := &Manifest{SchemaVersion: 1, Packages: map[string]PackageSpec{
		"jq": {Source: "chainguard/jq", Tag: "latest"},
	}}
	if err := SaveManifest(path, m); err == nil {
		t.Fatalf("SaveManifest with failing rename: want error")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("original unreadable after failed save: %v", err)
	}
	if string(got) != "original\n" {
		t.Errorf("original clobbered: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".dz-") {
			t.Errorf("orphaned tmp file left behind: %s", e.Name())
		}
	}
}

func TestAtomicWriteCreatesValidFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, LockFile)
	l := &Lock{Entries: map[string]LockEntry{
		"jq": {IndexDigest: "sha256:" + strings.Repeat("6f", 32), Platform: "linux/amd64",
			InstalledAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
	}}
	if err := SaveLock(path, l); err != nil {
		t.Fatalf("SaveLock: %v", err)
	}
	got, err := LoadLock(path)
	if err != nil {
		t.Fatalf("LoadLock: %v", err)
	}
	if got.Entries["jq"].IndexDigest != l.Entries["jq"].IndexDigest {
		t.Errorf("saved lock mismatch")
	}
}
