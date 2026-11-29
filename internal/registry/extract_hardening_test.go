package registry

import (
	"archive/tar"
	"os"
	"path/filepath"
	"testing"
)

// Regression tests for issue #2: tar symlink-parent escape.
//
// Before the fix, entry paths were validated lexically (safeJoin) but the
// OS followed symlink parents created by earlier tar entries, so
// [symlink esc -> ../outside, file esc/pwned] wrote outside the
// extraction directory. The extractor now records symlinks and resolves
// every entry path through them, rejecting any resolution that escapes
// dest (fail closed).

func entry(name string, typeflag byte, linkname, body string) tarEntry {
	e := tarEntry{hdr: tar.Header{Name: name, Typeflag: typeflag, Linkname: linkname}}
	if typeflag == tar.TypeReg {
		e.hdr.Mode = 0o644
		e.body = []byte(body)
	}
	return e
}

// mustRejectEscape asserts extraction fails and that nothing was written
// into the attacker-targeted outside directory.
func mustRejectEscape(t *testing.T, entries []tarEntry, outside string) {
	t.Helper()
	base := t.TempDir()
	dest := filepath.Join(base, "dest")
	err := extractTar(buildTar(t, entries), dest)
	if err == nil {
		t.Fatalf("expected escape rejection, extraction succeeded")
	}
	if _, statErr := os.Stat(outside); statErr == nil {
		t.Fatalf("attacker-controlled path %s was created despite rejection", outside)
	}
}

func TestExtractBlocksRelativeSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	mustRejectEscape(t, []tarEntry{
		entry("esc", tar.TypeSymlink, "../outside", ""),
		entry("esc/pwned.txt", tar.TypeReg, "", "got out"),
	}, outside)
}

func TestExtractBlocksDeepSymlinkChainEscape(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	mustRejectEscape(t, []tarEntry{
		entry("a", tar.TypeSymlink, "b", ""),
		entry("b", tar.TypeSymlink, "../outside", ""),
		entry("a/pwned.txt", tar.TypeReg, "", "got out"),
	}, outside)
}

func TestExtractBlocksHardlinkThroughEscapeSymlink(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	mustRejectEscape(t, []tarEntry{
		entry("esc", tar.TypeSymlink, "../outside", ""),
		entry("real.txt", tar.TypeReg, "", "content"),
		entry("hl", tar.TypeLink, "esc/pwned", ""),
	}, outside)
}

// Absolute symlink targets are rootfs-root-relative ("/" = dest root),
// matching how the shim resolves entrypoint symlinks in an unpacked
// rootfs. A symlink to the rootfs root is legitimate; traversal through
// it stays inside dest.
func TestExtractAllowsAbsoluteSymlinkToRoot(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "dest")
	entries := []tarEntry{
		entry("esc", tar.TypeSymlink, "/", ""),
		entry("esc/tmp/pwned.txt", tar.TypeReg, "", "inside"),
	}
	if err := extractTar(buildTar(t, entries), dest); err != nil {
		t.Fatalf("extract: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "tmp", "pwned.txt"))
	if err != nil {
		t.Fatalf("file should have landed inside dest/tmp: %v", err)
	}
	if string(got) != "inside" {
		t.Errorf("body: %q", got)
	}
}

// Legitimate relative symlinks keep working: usr/bin/tool ->
// ../../lib/tool resolves inside dest, target preserved verbatim.
func TestExtractAllowsLegitimateRelativeSymlink(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "dest")
	entries := []tarEntry{
		entry("lib/tool", tar.TypeReg, "", "#!/bin/sh\n"),
		entry("usr/bin/tool", tar.TypeSymlink, "../../lib/tool", ""),
	}
	if err := extractTar(buildTar(t, entries), dest); err != nil {
		t.Fatalf("extract: %v", err)
	}
	link, err := os.Readlink(filepath.Join(dest, "usr", "bin", "tool"))
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if link != "../../lib/tool" {
		t.Errorf("link target: %q", link)
	}
	if _, err := os.Stat(filepath.Join(dest, "lib", "tool")); err != nil {
		t.Fatalf("symlink does not resolve to lib/tool: %v", err)
	}
}

// A directory overwriting a recorded symlink un-records it: later
// entries under that path are treated as normal children again.
func TestExtractDirOverwriteUnrecordsSymlink(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	dest := filepath.Join(t.TempDir(), "dest")
	entries := []tarEntry{
		entry("esc", tar.TypeSymlink, "../outside", ""),
		{hdr: tar.Header{Name: "esc", Typeflag: tar.TypeDir, Mode: 0o755}},
		entry("esc/child.txt", tar.TypeReg, "", "safe child"),
	}
	if err := extractTar(buildTar(t, entries), dest); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("outside should not exist")
	}
	got, err := os.ReadFile(filepath.Join(dest, "esc", "child.txt"))
	if err != nil || string(got) != "safe child" {
		t.Fatalf("esc/child.txt: %v (%q)", err, got)
	}
}

// An escaping symlink that is never traversed stays as a harmless leaf
// (real rootfs images contain odd symlinks; they must not fail installs).
func TestExtractUntraversedEscapeSymlinkIsHarmlessLeaf(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "dest")
	entries := []tarEntry{
		entry("dangling", tar.TypeSymlink, "../../../nowhere", ""),
		entry("keep.txt", tar.TypeReg, "", "fine"),
	}
	if err := extractTar(buildTar(t, entries), dest); err != nil {
		t.Fatalf("extract: %v", err)
	}
	if _, err := os.Readlink(filepath.Join(dest, "dangling")); err != nil {
		t.Fatalf("symlink leaf missing: %v", err)
	}
}
