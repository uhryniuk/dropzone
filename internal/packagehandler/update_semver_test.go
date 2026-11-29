package packagehandler

import (
	"reflect"
	"testing"
)

// Regression for issue #7: "10.0.0" must be newer than "9.0.0"
// (lexicographic comparison sorted "10" < "9").
func TestNewerTagsSemverOrdering(t *testing.T) {
	tags := []string{"1.0.0", "9.0.0", "10.0.0", "11.0.0", "latest", "sha256-" + pad64("a") + ".sig", "1.1.0-rc1", "2024-01-15"}
	got := newerTagsThan("9.0.0", tags)
	// "2024-01-15" is a plain tag compared lexicographically against a
	// semver current ("2" < "9") — excluded. Mixed-scheme ordering
	// remains best-effort by design.
	want := []string{"10.0.0", "11.0.0"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("newerTagsThan(9.0.0) = %v, want %v (semver ascending first)", got, want)
	}
}

// GreatestTag picks the highest semver regardless of group order.
func TestGreatestTag(t *testing.T) {
	if got := GreatestTag([]string{"2024-12-31", "10.0.0", "9.9.9", "2025-01-02"}); got != "10.0.0" {
		t.Errorf("greatest = %q, want 10.0.0", got)
	}
	if got := GreatestTag([]string{"2025-01-02", "2024-01-01"}); got != "2025-01-02" {
		t.Errorf("plain greatest = %q", got)
	}
	if got := GreatestTag(nil); got != "" {
		t.Errorf("empty = %q", got)
	}
}

// v-prefixes parse; prereleases are excluded unless current is one.
func TestNewerTagsVPrefixAndPrerelease(t *testing.T) {
	tags := []string{"v2.0.0", "2.1.0", "3.0.0-rc1"}
	got := newerTagsThan("v1.0.0", tags)
	want := []string{"v2.0.0", "2.1.0"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v (prerelease excluded, v-prefix handled)", got, want)
	}
}

func pad64(s string) string {
	for len(s) < 64 {
		s += s
	}
	return s[:64]
}
