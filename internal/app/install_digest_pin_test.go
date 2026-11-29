package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	gcrregistry "github.com/google/go-containerregistry/pkg/registry"

	"github.com/uhryniuk/dropzone/internal/packagehandler"
)

// Regression for issue #6: digest-pinned installs. Previously
// `img@sha256:...` resolved into tag "sha256:..." producing an invalid
// FullReference (`img:sha256:...`) and a confusing parse failure.
func TestInstallByDigestPin(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")
	indexDigest, _ := pushOneLayerIndex(t, hostAddr, "tool", "latest", []byte("v1"), srv.Client().Transport)

	a := buildAppForRegistry(t, srv, hostAddr)
	ctx := context.Background()
	opts := packagehandler.InstallOptions{AllowUnsigned: true}

	// Install by digest (using the index digest we just pushed).
	res, err := a.PackageHandler.InstallPackage(ctx, hostAddr+"/tool@"+indexDigest.String(), opts)
	if err != nil {
		if strings.Contains(err.Error(), "dynamic loader") {
			t.Skipf("dynamic test binary; skipping: %v", err)
		}
		t.Fatalf("install by digest: %v", err)
	}
	if res.Tag != "" {
		t.Errorf("pinned install Tag should be empty, got %q", res.Tag)
	}

	meta, err := a.LocalStore.GetMetadata("tool")
	if err != nil {
		t.Fatal(err)
	}
	if meta.PinnedDigest != indexDigest.String() {
		t.Errorf("PinnedDigest: got %q, want %q", meta.PinnedDigest, indexDigest.String())
	}
	if meta.Tag != "" {
		t.Errorf("Tag should be empty for a pinned install, got %q", meta.Tag)
	}
	if meta.Digest != indexDigest.String() {
		t.Errorf("Digest should be the pinned digest, got %q", meta.Digest)
	}

	// Update check: pinned → no drift, no newer tags, Pinned reported —
	// even though the tag itself moved upstream.
	pushOneLayerIndex(t, hostAddr, "tool", "latest", []byte("v2-moved"), srv.Client().Transport)
	pushOneLayer(t, hostAddr, "tool", "2.0", []byte("v2"), srv.Client().Transport)

	info, err := a.PackageHandler.CheckUpdate(ctx, "tool")
	if err != nil {
		t.Fatalf("CheckUpdate: %v", err)
	}
	if !info.Pinned {
		t.Error("Pinned should be reported")
	}
	if info.HasUpdate() {
		t.Errorf("pinned packages must not report updates; got %+v", info)
	}
}
