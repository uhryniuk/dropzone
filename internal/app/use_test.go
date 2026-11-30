package app

import (
	"strings"
	"testing"

	"github.com/uhryniuk/dropzone/internal/manifest"
	"github.com/uhryniuk/dropzone/internal/ref"
)

// Key + spec derivation (#16 unit tests).
func TestUseSpecFromRef(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		as        string
		wantKey   string
		wantSrc   string
		wantTag   string
		wantDig   string
		wantUnsig bool
	}{
		{"short", "jq", "", "jq", "jq", "latest", "", false},
		{"short@tag", "jq@1.7", "", "jq", "jq", "1.7", "", false},
		{"config name", "chainguard/jq", "", "jq", "chainguard/jq", "latest", "", false},
		{"host", "ghcr.io/org/img@v1.2.3", "", "img", "ghcr.io/org/img", "v1.2.3", "", false},
		{"alias expanded", "ghcr:org/img", "", "img", "ghcr.io/org/img", "latest", "", false},
		{"docker library", "docker:jq", "", "jq", "docker.io/library/jq", "latest", "", false},
		{"as override", "chainguard/jq@1.7", "myjq", "myjq", "chainguard/jq", "1.7", "", false},
		{"digest pin", "chainguard/jq@sha256:" + rep("aa", 32), "", "jq", "chainguard/jq", "", "sha256:" + rep("aa", 32), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ref.ParseRef(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			key, spec := useSpecFromRef(p, useOptions{As: tc.as})
			if key != tc.wantKey {
				t.Errorf("key: got %q, want %q", key, tc.wantKey)
			}
			if spec.Source != tc.wantSrc {
				t.Errorf("source: got %q, want %q", spec.Source, tc.wantSrc)
			}
			if spec.Tag != tc.wantTag {
				t.Errorf("tag: got %q, want %q", spec.Tag, tc.wantTag)
			}
			if spec.Digest != tc.wantDig {
				t.Errorf("digest: got %q, want %q", spec.Digest, tc.wantDig)
			}
		})
	}
}

func TestUseSpecAllowUnsignedRecorded(t *testing.T) {
	p, _ := ref.ParseRef("jq")
	_, spec := useSpecFromRef(p, useOptions{AllowUnsigned: true})
	if spec.RequireSigned == nil || *spec.RequireSigned {
		t.Errorf("require_signed not recorded false: %+v", spec.RequireSigned)
	}
}

func TestSourceWithVersion(t *testing.T) {
	if got := sourceWithVersion(manifest.PackageSpec{Source: "chainguard/jq", Tag: "latest"}); got != "chainguard/jq:latest" {
		t.Errorf("tag form: %q", got)
	}
	// shortDigest truncates to 19 chars + ellipsis
	if got := sourceWithVersion(manifest.PackageSpec{Source: "c/jq", Digest: "sha256:" + rep("ab", 32)}); !strings.HasPrefix(got, "c/jq@sha256:abab") {
		t.Errorf("digest form (short): %q", got)
	}
}

func rep(s string, n int) string {
	out := ""
	for len(out) < n*2 {
		out += s
	}
	return out
}
