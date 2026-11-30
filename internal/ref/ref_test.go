package ref

import (
	"errors"
	"strings"
	"testing"
)

// dig builds a valid sha256 digest from a repeating pair.
func dig(pair string) string { return "sha256:" + strings.Repeat(pair, 32) }

// --- the #13 table (every dz use spec form parses) ---

func TestParseRefTable(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		hint    string
		image   string
		tag     string
		digest  string
		expl    bool
		wantErr error
	}{
		// short forms
		{"bare name", "jq", "", "jq", "latest", "", false, nil},
		{"name:tag", "jq:1.7", "", "jq", "1.7", "", true, nil},
		{"name@tag", "jq@1.7", "", "jq", "1.7", "", true, nil},
		{"name@latest explicit", "jq@latest", "", "jq", "latest", "", true, nil},
		{"digest pin short", "jq@" + dig("aa"), "", "jq", "", dig("aa"), true, nil},

		// config-name forms
		{"reg/name", "chainguard/jq", "chainguard", "jq", "latest", "", false, nil},
		{"reg/name@tag", "chainguard/jq@1.7", "chainguard", "jq", "1.7", "", true, nil},
		{"reg/name:tag", "chainguard/jq:1.7", "chainguard", "jq", "1.7", "", true, nil},
		{"deep path", "greata/deep/path/img", "greata", "deep/path/img", "latest", "", false, nil},

		// host forms
		{"host/path", "ghcr.io/org/img", "ghcr.io", "org/img", "latest", "", false, nil},
		{"host/path@tag", "ghcr.io/org/img@v1.2.3", "ghcr.io", "org/img", "v1.2.3", "", true, nil},
		{"host:port/path", "localhost:5000/x", "localhost:5000", "x", "latest", "", false, nil},
		{"host:port/path:tag", "localhost:5000/x:tag", "localhost:5000", "x", "tag", "", true, nil},
		{"host:port/path@tag", "localhost:5000/x@tag", "localhost:5000", "x", "tag", "", true, nil},
		{"host deep path pinned", "registry.example/deep/path/img@" + dig("cd"),
			"registry.example", "deep/path/img", "", dig("cd"), true, nil},

		// aliases (#13: ghcr: → ghcr.io, docker: → docker.io + library/)
		{"ghcr alias", "ghcr:org/img", "ghcr.io", "org/img", "latest", "", false, nil},
		{"ghcr alias@tag", "ghcr:org/img@v2", "ghcr.io", "org/img", "v2", "", true, nil},
		{"docker alias single", "docker:jq", "docker.io", "library/jq", "latest", "", false, nil},
		{"docker alias single:tag", "docker:jq:1.7", "docker.io", "library/jq", "1.7", "", true, nil},
		{"docker alias org path", "docker:myorg/jq", "docker.io", "myorg/jq", "latest", "", false, nil},
		{"docker alias digest", "docker:jq@" + dig("ee"), "docker.io", "library/jq", "", dig("ee"), true, nil},

		// errors
		{"empty", "", "", "", "", "", false, ErrEmptyRef},
		{"spaces only", "   ", "", "", "", "", false, ErrEmptyRef},
		{"bare @", "@", "", "", "", "", false, ErrMissingAt},
		{"missing image", "@1.7", "", "", "", "", false, ErrMissingAt},
		{"missing version", "jq@", "", "", "", "", false, ErrMissingAt},
		{"bad digest", "jq@sha256:zz", "", "", "", "", false, ErrBadDigest},
		{"short digest", "jq@sha256:abc", "", "", "", "", false, ErrBadDigest},
		{"leading slash", "/img", "", "", "", "", false, ErrMissingPart},
		{"alias with empty image", "ghcr:/img", "", "", "", "", false, ErrMissingPart},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseRef(tc.in)
			if tc.wantErr != nil {
				if err == nil {
					t.Fatalf("want error %v, got %+v", tc.wantErr, p)
				}
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("want error %v, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if p.RegistryHint != tc.hint {
				t.Errorf("hint: got %q, want %q", p.RegistryHint, tc.hint)
			}
			if p.Image != tc.image {
				t.Errorf("image: got %q, want %q", p.Image, tc.image)
			}
			if p.Tag != tc.tag {
				t.Errorf("tag: got %q, want %q", p.Tag, tc.tag)
			}
			if p.Digest != tc.digest {
				t.Errorf("digest: got %q, want %q", p.Digest, tc.digest)
			}
			if p.Explicit != tc.expl {
				t.Errorf("explicit: got %v, want %v", p.Explicit, tc.expl)
			}
		})
	}
}

// --- property: last-@ splitting is unambiguous on realistic inputs ---

func TestLastAtSplit(t *testing.T) {
	// '@' never appears in image paths, so even weird hosts+ports
	// survive the split.
	cases := []struct{ in, image, ver string }{
		{"localhost:5000/x@1.0", "localhost:5000/x", "1.0"},
		{"my@weird:tag", "my", "weird:tag"}, // last @ wins
		{"a/b/c@sha256:" + strings.Repeat("ab", 32), "a/b/c", "sha256:" + strings.Repeat("ab", 32)},
	}
	for _, tc := range cases {
		p, err := ParseRef(tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		got := p.Image
		if p.RegistryHint != "" {
			got = p.RegistryHint + "/" + p.Image
		}
		if got != tc.image {
			t.Errorf("%s: image %q, want %q", tc.in, got, tc.image)
		}
	}
}

// --- fuzz-lite: generated combinations all parse or error cleanly ---

func TestGeneratedCombinations(t *testing.T) {
	images := []string{"jq", "chainguard/jq", "ghcr.io/org/img", "localhost:5000/x", "ghcr:org/img", "docker:jq"}
	versions := []string{"", ":1.7", "@1.7", "@latest", "@" + dig("aa"), ":v2.0.1", "@v2"}
	for _, img := range images {
		for _, ver := range versions {
			p, err := ParseRef(img + ver)
			if err != nil {
				t.Errorf("%q: unexpected error %v", img+ver, err)
				continue
			}
			if p.Image == "" {
				t.Errorf("%q: empty image", img+ver)
			}
			if p.Digest != "" && p.Tag != "" {
				t.Errorf("%q: digest and tag both set", img+ver)
			}
			if p.Digest == "" && p.Tag == "" {
				t.Errorf("%q: neither digest nor tag", img+ver)
			}
		}
	}
}

// --- explicit flag semantics (dz use needs "pin what I said") ---

func TestExplicitVersionFlag(t *testing.T) {
	impl, _ := ParseRef("jq")
	if impl.Explicit {
		t.Errorf("bare jq: Explicit should be false")
	}
	expl, _ := ParseRef("jq:latest")
	if !expl.Explicit {
		t.Errorf("jq:latest: Explicit should be true (user said it)")
	}
}
