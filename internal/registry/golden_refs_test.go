package registry

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/uhryniuk/dropzone/internal/config"
)

// TestGoldenRefsV01: the ref-v2 refactor (#13) must parse every v0.1
// form IDENTICALLY. The golden file was captured from the pre-refactor
// resolver (property test per #13's acceptance criteria).
func TestGoldenRefsV01(t *testing.T) {
	data, err := os.ReadFile("testdata/golden_refs_v01.json")
	if err != nil {
		t.Fatalf("golden fixture: %v", err)
	}
	var rows []struct {
		Ref, Registry, URL, Image, Tag, Digest, Err string
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}

	cfg, _ := config.DefaultConfig()
	cfg.UpsertRegistry(config.RegistryConfig{Name: "greata", URL: "git.greatape.dev/dilly"})
	m := NewManager(cfg, func() error { return nil }, nil, nil)

	for _, want := range rows {
		got, err := m.Resolve(want.Ref)
		if want.Err != "" {
			if err == nil || err.Error() != want.Err {
				t.Errorf("%s: want error %q, got %v", want.Ref, want.Err, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", want.Ref, err)
			continue
		}
		if got.Registry.Name != want.Registry || got.Registry.URL != want.URL ||
			got.Image != want.Image || got.Tag != want.Tag || got.Digest != want.Digest {
			t.Errorf("%s: got %s|%s|%s|%s|%s, want %s|%s|%s|%s|%s",
				want.Ref, got.Registry.Name, got.Registry.URL, got.Image, got.Tag, got.Digest,
				want.Registry, want.URL, want.Image, want.Tag, want.Digest)
		}
	}
}
