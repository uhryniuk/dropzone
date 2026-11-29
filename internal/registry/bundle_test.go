package registry

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	gcrregistry "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	gcrremote "github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

func TestFetchBundleViaSidecarTag(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	client := NewClient("").WithTransport(srv.Client().Transport)

	// 1. Push a main image we can compute the digest of.
	mainImg := mustEmptyImage(t)
	mainRef, err := name.ParseReference(host + "/foo:latest")
	if err != nil {
		t.Fatal(err)
	}
	if err := gcrremote.Write(mainRef, mainImg, append(client.opts, gcrremote.WithTransport(srv.Client().Transport))...); err != nil {
		t.Fatal(err)
	}
	mainDigest, err := mainImg.Digest()
	if err != nil {
		t.Fatal(err)
	}

	// 2. Push a sidecar at sha256-<hex>.sig with the bundle annotation.
	const wantBundle = `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","content":"placeholder"}`
	sidecarLayer := mustTarLayer(t, "sig", []byte("payload"))
	sidecarImg, err := mutate.Append(empty.Image, mutate.Addendum{
		Layer:       sidecarLayer,
		Annotations: map[string]string{"dev.sigstore.cosign/bundle": wantBundle},
	})
	if err != nil {
		t.Fatal(err)
	}
	sidecarTag, _ := digestToSidecarTag(mainDigest.String())
	sidecarRef, _ := name.ParseReference(host + "/foo:" + sidecarTag)
	if err := gcrremote.Write(sidecarRef, sidecarImg, append(client.opts, gcrremote.WithTransport(srv.Client().Transport))...); err != nil {
		t.Fatalf("push sidecar: %v", err)
	}

	// 3. FetchBundle should locate the sidecar and return the bundle.
	got, err := client.FetchBundle(context.Background(),
		ResolvedRef{Registry: &Registry{Name: "fake", URL: host}, Image: "foo", Tag: "latest"},
		mainDigest.String())
	if err != nil {
		t.Fatalf("FetchBundle: %v", err)
	}
	// The fixture is a v0.3 protobuf bundle JSON (no SignedEntryTimestamp),
	// so FetchBundle should return it as Modern.
	if string(got.Modern) != wantBundle {
		t.Errorf("bundle: got %q, want %q", got.Modern, wantBundle)
	}
	if got.Legacy != nil {
		t.Errorf("expected Legacy to be nil for a v0.3 bundle")
	}
}

func TestFetchBundleNoSidecarReturnsNotFound(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	client := NewClient("").WithTransport(srv.Client().Transport)

	// Make a digest that matches no image. Registry will 404 on both the
	// sidecar tag and the referrers query.
	madeUpDigest := "sha256:" + hex.EncodeToString(sha256.New().Sum(nil)) // sha256 of empty
	_, err := client.FetchBundle(context.Background(),
		ResolvedRef{Registry: &Registry{Name: "fake", URL: host}, Image: "foo", Tag: "latest"},
		madeUpDigest)
	if !errors.Is(err, ErrBundleNotFound) {
		t.Errorf("want ErrBundleNotFound, got %v", err)
	}
}

func TestDigestToSidecarTag(t *testing.T) {
	tag, err := digestToSidecarTag("sha256:abc123")
	if err != nil {
		t.Fatal(err)
	}
	if tag != "sha256-abc123.sig" {
		t.Errorf("tag: got %q", tag)
	}

	if _, err := digestToSidecarTag("md5:bad"); err == nil {
		t.Error("expected error for non-sha256 digest")
	}
}

func TestLooksLikeJSON(t *testing.T) {
	cases := map[string]bool{
		`{"k":"v"}`:    true,
		`  {"k":"v"}`:  true, // leading whitespace ok
		"\n\t{}":       true,
		`["array"]`:    false,
		"plain string": false,
		"":             false,
	}
	for in, want := range cases {
		if got := looksLikeJSON(in); got != want {
			t.Errorf("looksLikeJSON(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestIsSigstoreBundleMediaType(t *testing.T) {
	cases := map[string]bool{
		"application/vnd.dev.sigstore.bundle.v0.3+json": true,
		"application/vnd.dev.sigstore.bundle.v0.4+json": true,
		"application/vnd.dev.cosignproject.v0.1+json":   false,
		"":                         false,
		"application/octet-stream": false,
	}
	for in, want := range cases {
		if got := isSigstoreBundleMediaType(in); got != want {
			t.Errorf("isSigstoreBundleMediaType(%q) = %v, want %v", in, got, want)
		}
	}
}

// mustEmptyImage builds a minimal, valid OCI image with no layers. Used
// when a test only cares about its digest, not its content.
func mustEmptyImage(t *testing.T) v1.Image {
	t.Helper()
	img, err := mutate.AppendLayers(empty.Image, mustTarLayer(t, "marker", []byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func mustTarLayer(t *testing.T, name string, content []byte) v1.Layer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg})
	_, _ = tw.Write(content)
	_ = tw.Close()
	bs := buf.Bytes()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(bs)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return layer
}

// Regression for issue #1 (secondary): index-digest signing convention.
// GHCR + `cosign sign image:tag` sign the tag-resolved (index) digest;
// Chainguard signs platform children. FetchBundle tries the primary
// digest first and falls back, reporting which digest the bundle binds.
func TestFetchBundleIndexThenChildFallback(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	client := NewClient("").WithTransport(srv.Client().Transport)
	remoteOpts := append(client.opts, gcrremote.WithTransport(srv.Client().Transport))

	mainImg := mustEmptyImage(t)
	mainRef, _ := name.ParseReference(host + "/foo:latest")
	if err := gcrremote.Write(mainRef, mainImg, remoteOpts...); err != nil {
		t.Fatal(err)
	}
	// Wrap in an index: the tag resolves to the index digest; the
	// platform child is mainImg's digest.
	idx := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{
		Add: mainImg,
		Descriptor: v1.Descriptor{
			MediaType: types.MediaType("application/vnd.oci.image.manifest.v1+json"),
			Platform:  &v1.Platform{OS: runtime.GOOS, Architecture: runtime.GOARCH},
		},
	})
	idxDigest, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	idxRef, _ := name.ParseReference(host + "/foo:idx")
	if err := gcrremote.WriteIndex(idxRef, idx, remoteOpts...); err != nil {
		t.Fatal(err)
	}
	childDigest, err := mainImg.Digest()
	if err != nil {
		t.Fatal(err)
	}

	const bundleJSON = `{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json","content":"placeholder"}`
	pushSidecar := func(digest v1.Hash) {
		t.Helper()
		sidecarImg, err := mutate.Append(empty.Image, mutate.Addendum{
			Layer:       mustTarLayer(t, "sig", []byte("payload")),
			Annotations: map[string]string{"dev.sigstore.cosign/bundle": bundleJSON},
		})
		if err != nil {
			t.Fatal(err)
		}
		sidecarTag, err := digestToSidecarTag(digest.String())
		if err != nil {
			t.Fatal(err)
		}
		sidecarRef, _ := name.ParseReference(host + "/foo:" + sidecarTag)
		if err := gcrremote.Write(sidecarRef, sidecarImg, remoteOpts...); err != nil {
			t.Fatal(err)
		}
	}
	ref := ResolvedRef{Registry: &Registry{Name: "fake", URL: host}, Image: "foo", Tag: "idx"}

	// Case 1: index-digest signing (GHCR convention). Sidecar only on
	// the index digest — fallback to child yields nothing, primary wins.
	pushSidecar(idxDigest)
	got, err := client.FetchBundle(context.Background(), ref, idxDigest.String(), childDigest.String())
	if err != nil {
		t.Fatalf("index-signed fetch: %v", err)
	}
	if got.BoundDigest != idxDigest.String() {
		t.Errorf("BoundDigest: got %q, want index digest %q", got.BoundDigest, idxDigest.String())
	}
	if string(got.Modern) != bundleJSON {
		t.Errorf("bundle mismatch")
	}

	// Case 2: child-digest signing (Chainguard convention). Sidecar only
	// on the child — primary (index) misses, fallback finds it. Repo
	// "bar" carries only a child sidecar.
	mainImg2 := mustEmptyImage(t)
	mainRef2, _ := name.ParseReference(host + "/bar:latest")
	if err := gcrremote.Write(mainRef2, mainImg2, remoteOpts...); err != nil {
		t.Fatal(err)
	}
	childDigest2, _ := mainImg2.Digest()
	pushSidecar2 := func(repo, digest string) {
		t.Helper()
		sidecarImg, err := mutate.Append(empty.Image, mutate.Addendum{
			Layer:       mustTarLayer(t, "sig", []byte("payload")),
			Annotations: map[string]string{"dev.sigstore.cosign/bundle": bundleJSON},
		})
		if err != nil {
			t.Fatal(err)
		}
		sidecarTag, err := digestToSidecarTag(digest)
		if err != nil {
			t.Fatal(err)
		}
		sidecarRef, _ := name.ParseReference(host + "/" + repo + ":" + sidecarTag)
		if err := gcrremote.Write(sidecarRef, sidecarImg, remoteOpts...); err != nil {
			t.Fatal(err)
		}
	}
	pushSidecar2("bar", childDigest2.String())
	got2, err := client.FetchBundle(context.Background(),
		ResolvedRef{Registry: &Registry{Name: "fake", URL: host}, Image: "bar", Tag: "latest"},
		idxDigest.String(), childDigest2.String())
	if err != nil {
		t.Fatalf("child-signed fetch: %v", err)
	}
	if got2.BoundDigest != childDigest2.String() {
		t.Errorf("BoundDigest: got %q, want child digest %q", got2.BoundDigest, childDigest2.String())
	}
}
