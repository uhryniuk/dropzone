package app

import (
	"strings"
	"testing"
	"time"

	"github.com/uhryniuk/dropzone/internal/localstore"
	"github.com/uhryniuk/dropzone/internal/manifest"
)

func TestImportKeyBasic(t *testing.T) {
	m := localstore.PackageMetadata{Name: "jq", Image: "chainguard/jq", Registry: "chainguard", Tag: "latest", SignatureVerified: true}
	key, spec, warn := importKey(m, &manifest.Manifest{Packages: map[string]manifest.PackageSpec{}})
	if key != "jq" || warn != "" {
		t.Errorf("key/warn: %q / %q", key, warn)
	}
	if spec.Source != "chainguard/chainguard/jq" {
		// Registry field stores the registry NAME; source = registry + "/" + image
		t.Errorf("source: %q", spec.Source)
	}
}

func TestImportKeyLegacyNoImage(t *testing.T) {
	m := localstore.PackageMetadata{Name: "python", Tag: "3.12"}
	key, spec, _ := importKey(m, &manifest.Manifest{Packages: map[string]manifest.PackageSpec{}})
	if key != "python" || spec.Source != "python" || spec.Tag != "3.12" {
		t.Errorf("legacy: key=%q spec=%+v", key, spec)
	}
}

func TestImportKeyDigestPinStaysPinned(t *testing.T) {
	dig := "sha256:" + strings.Repeat("ab", 32)
	m := localstore.PackageMetadata{Name: "jq", Image: "chainguard/jq", Registry: "chainguard", PinnedDigest: dig}
	_, spec, _ := importKey(m, &manifest.Manifest{Packages: map[string]manifest.PackageSpec{}})
	if spec.Digest != dig || spec.Tag != "" {
		t.Errorf("pin lost: %+v", spec)
	}
}

func TestImportKeyCollisionSourceQualified(t *testing.T) {
	mf := &manifest.Manifest{SchemaVersion: 1, Packages: map[string]manifest.PackageSpec{
		"crane": {Source: "chainguard/crane", Tag: "latest"},
	}}
	m := localstore.PackageMetadata{Name: "crane", Image: "greata/crane", Registry: "greata", Tag: "latest"}
	key, _, warn := importKey(m, mf)
	if key != "greata-greata-crane" || warn == "" {
		t.Errorf("collision: key=%q warn=%q", key, warn)
	}
}

func TestImportUnsignedRecorded(t *testing.T) {
	m := localstore.PackageMetadata{Name: "x", Image: "r/x", Tag: "latest", SignatureVerified: false}
	_, spec, _ := importKey(m, &manifest.Manifest{Packages: map[string]manifest.PackageSpec{}})
	if spec.RequireSigned == nil || *spec.RequireSigned {
		t.Errorf("unsigned install must import require_signed: false")
	}
}

func TestImportLockEntryCarriesDiskTruth(t *testing.T) {
	ts := time.Date(2026, 11, 28, 19, 0, 0, 0, time.UTC)
	m := localstore.PackageMetadata{
		IndexDigest: "sha256:" + strings.Repeat("aa", 32), ChildDigest: "sha256:" + strings.Repeat("bb", 32),
		Platform: "linux/arm64", Signer: "chainguard", InstalledAt: ts,
	}
	e := importLockEntry(m)
	if e.IndexDigest != m.IndexDigest || e.ChildDigest != m.ChildDigest || e.Platform != "linux/arm64" ||
		e.VerifiedBy != "chainguard" || !e.InstalledAt.Equal(ts) {
		t.Errorf("lock entry: %+v", e)
	}
}
