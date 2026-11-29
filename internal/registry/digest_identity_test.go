package registry

import (
	"runtime"
	"testing"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Regression for issue #1: the digest identity between install and update.
//
// Pull must report the tag-resolved digest (the index digest for
// manifest-list images) as Info.Digest — that is the identity update
// checks compare against (Client.Digest on a tag) and the identity the
// ecosystem signs (cosign signs the tag-resolved digest). Before this
// fix, Pull reported the platform-child digest, so SameTagRebuild() was
// always true for multi-arch images and `dz update` re-installed on
// every run.
func TestPullIndexDigestIdentity(t *testing.T) {
	host, client := startInProcessRegistry(t)

	img := buildImage(t, runtime.GOOS, runtime.GOARCH, []string{"/usr/bin/tool"}, map[string]string{
		"usr/bin/tool": "native",
	})
	idx := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{
		Add: img,
		Descriptor: v1.Descriptor{
			MediaType: types.MediaType("application/vnd.oci.image.manifest.v1+json"),
			Platform:  &v1.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH},
		},
	})
	pushIndex(t, host, "tool", "latest", idx, client)

	resolved := &ResolvedRef{
		Registry: &Registry{Name: "test", URL: host},
		Image:    "tool",
		Tag:      "latest",
	}

	// What `dz update` compares against (remote.Get on the tag).
	digest, err := client.Digest(t.Context(), resolved.Registry, "tool", "latest")
	if err != nil {
		t.Fatalf("Digest: %v", err)
	}

	// What install records (Pull).
	staging := t.TempDir()
	info, err := client.Pull(t.Context(), resolved, staging)
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}

	if info.Digest != digest {
		t.Fatalf("install digest %s != update-check digest %s — SameTagRebuild would always fire", info.Digest, digest)
	}
	if info.ChildDigest == "" {
		t.Fatal("ChildDigest must be populated for index images")
	}
	if info.ChildDigest == info.Digest {
		t.Fatal("ChildDigest must differ from the index digest for multi-arch images")
	}
}
