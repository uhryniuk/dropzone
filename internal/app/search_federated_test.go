package app

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/uhryniuk/dropzone/internal/config"
	"github.com/uhryniuk/dropzone/internal/registry"
)

// --- #48: federated grouped search rendering (design §4) ---

func TestRenderFederatedSearchGroupsBySource(t *testing.T) {
	var out bytes.Buffer
	results := []searchResult{
		{Registry: config.RegistryConfig{Name: "greata", URL: "git.greatape.dev/dilly"},
			Names: []string{"dilly/crane", "dilly/hello-dz"}},
		{Registry: config.RegistryConfig{Name: "dz-smoke", URL: "ghcr.io/uhryniuk"},
			Names: []string{"dz-smoke"}},
	}
	installed := map[string]bool{
		"greata/dilly/hello-dz": true,
		"dz-smoke/dz-smoke":     true,
	}
	renderFederatedSearch(&out, results, installed, "")
	got := out.String()
	// Sweep order preserved, groups labeled, installed marked.
	if !strings.Contains(got, "git.greatape.dev/dilly (2 matches)") {
		t.Errorf("greata group header missing: %q", got)
	}
	if !strings.Contains(got, "  dilly/hello-dz  [installed]") {
		t.Errorf("installed marker missing: %q", got)
	}
	if !strings.Contains(got, "  dilly/crane\n") {
		t.Errorf("uninstalled entry missing marker-free: %q", got)
	}
	if !strings.Contains(got, "ghcr.io/uhryniuk (1 match)") {
		t.Errorf("singular 'match' wrong: %q", got)
	}
	if strings.Index(got, "git.greatape.dev") > strings.Index(got, "ghcr.io") && strings.Contains(got, "ghcr.io") {
		// greata is first in the slice; it must render first.
		t.Errorf("sweep order not preserved:\n%s", got)
	}
}

func TestRenderFederatedSearchIsolatesFailures(t *testing.T) {
	var out bytes.Buffer
	results := []searchResult{
		{Registry: config.RegistryConfig{Name: "greata", URL: "git.greatape.dev"},
			Names: []string{"dilly/crane"}},
		{Registry: config.RegistryConfig{Name: "chainguard", URL: "docker.io/chainguard"},
			Err: registry.ErrCatalogUnavailable},
		{Registry: config.RegistryConfig{Name: "private", URL: "registry.mycorp.example"},
			Err: registry.ErrCatalogAuth},
		{Registry: config.RegistryConfig{Name: "dead", URL: "registry.dead.example"},
			Err: errors.New("connection refused")},
	}
	renderFederatedSearch(&out, results, nil, "")
	got := out.String()
	for _, want := range []string{
		"git.greatape.dev (1 match)",
		"docker.io/chainguard (unavailable)",
		"does not expose /v2/_catalog",
		"registry.mycorp.example (unavailable)",
		"requires authentication",
		"registry.dead.example (unavailable)",
		"error: connection refused",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in output:\n%s", want, got)
		}
	}
	// The failure of one source must not stop the others: greata's match
	// still listed after two failures above it.
	if !strings.Contains(got, "  dilly/crane\n") {
		t.Errorf("good source's results lost:\n%s", got)
	}
}

func TestRenderFederatedSearchTermFilter(t *testing.T) {
	var out bytes.Buffer
	results := []searchResult{
		{Registry: config.RegistryConfig{Name: "greata", URL: "git.greatape.dev"},
			Names: []string{"dilly/crane", "dilly/hello-dz"}},
	}
	renderFederatedSearch(&out, results, nil, "hello")
	got := out.String()
	if !strings.Contains(got, "dilly/hello-dz") || strings.Contains(got, "dilly/crane") {
		t.Errorf("term filter wrong:\n%s", got)
	}
	// No match anywhere → clear message.
	out.Reset()
	renderFederatedSearch(&out, results, nil, "zzz")
	if !strings.Contains(out.String(), `No images matched "zzz"`) {
		t.Errorf("no-match message missing:\n%s", out.String())
	}
}

func TestRenderFederatedSearchEmptySweep(t *testing.T) {
	// Disabled-everything → command prints a hint; renderer with zero
	// results and a term says no match.
	var out bytes.Buffer
	renderFederatedSearch(&out, nil, nil, "")
	if out.String() != "" {
		t.Errorf("empty results with no term: want empty output, got %q", out.String())
	}
}
