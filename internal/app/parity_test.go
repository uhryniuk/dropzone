package app

// Parity goldens (#25): the DESIGN v2 §7 invariant — "same commands,
// flags, file formats, output shapes, exit codes" between Linux and
// macOS — enforced by golden files. The CI matrix runs this test on
// both OSes; each normalizes the explicitly-allowed divergence fields
// (platform strings, home paths) and compares to the same checked-in
// goldens. The normalizer's allow-list IS the divergence ledger.
//
// Deterministic surface only: --json outputs and help text (no
// registry/network, no wall-clock, no PATH-dependent resolution).

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// normalizeParity masks the explicitly-allowed divergence fields. If a
// new field needs masking, it must be added here AND to DESIGN v2 §7 —
// that edit is the divergence ledger entry.
func normalizeParity(s string) string {
	home, _ := os.UserHomeDir()
	repl := strings.NewReplacer(
		home, "$HOME",
		runtime.GOOS, "$GOOS",
		runtime.GOARCH, "$GOARCH",
		runtime.GOOS+"/"+runtime.GOARCH, "$GOOS/$GOARCH",
	)
	return repl.Replace(s)
}

func goldenPath(name string) string {
	return filepath.Join("testdata", "parity", name+".golden.txt")
}

// newRootCommandForTest builds the real command tree. No network, no
// user store touched by the parity surface (version/help only).
func newRootCommandForTest() *cobra.Command {
	return New().SetupCommands()
}

func assertGolden(t *testing.T, name string, got string) {
	t.Helper()
	got = normalizeParity(got)
	want, err := os.ReadFile(goldenPath(name))
	if err != nil {
		// First run on a new machine: write the golden so the other
		// matrix OS compares against it. CI never hits this (goldens
		// are checked in).
		if os.Getenv("DZ_WRITE_PARITY_GOLDENS") == "1" {
			if err := os.MkdirAll(filepath.Dir(goldenPath(name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(goldenPath(name), []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("wrote golden %s", name)
			return
		}
		t.Fatalf("golden missing (run with DZ_WRITE_PARITY_GOLDENS=1 to record): %s", goldenPath(name))
	}
	if string(want) != got {
		t.Errorf("PARITY VIOLATION in %s — output shape diverged between platforms.\n--- golden ---\n%s\n--- this platform (%s/%s) ---\n%s",
			name, want, runtime.GOOS, runtime.GOARCH, got)
	}
}

// TestParityVersion: dz version shape.
func TestParityVersion(t *testing.T) {
	var out bytes.Buffer
	cmd := newRootCommandForTest()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"version"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	assertGolden(t, "version", out.String())
}

// TestParityHelp: the command surface (names + flags) must be identical.
func TestParityHelp(t *testing.T) {
	var out bytes.Buffer
	cmd := newRootCommandForTest()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--help"})
	_ = cmd.Execute() // help exits 0 via cobra
	assertGolden(t, "help", out.String())
}
