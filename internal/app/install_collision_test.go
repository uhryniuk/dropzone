package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	gcrregistry "github.com/google/go-containerregistry/pkg/registry"

	"github.com/uhryniuk/dropzone/internal/packagehandler"
)

// Regression for issue #4: two same-basename images from different
// sources must not silently clobber each other. The second install is
// refused with a --as suggestion; --as installs side by side.
func TestInstallNameCollisionRefused(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")

	pushOneLayer(t, hostAddr, "a/jq", "latest", []byte("v1"), srv.Client().Transport)
	pushOneLayer(t, hostAddr, "b/jq", "latest", []byte("v2"), srv.Client().Transport)

	a := buildAppForRegistry(t, srv, hostAddr)
	ctx := context.Background()
	opts := packagehandler.InstallOptions{AllowUnsigned: true}

	if _, err := a.PackageHandler.InstallPackage(ctx, hostAddr+"/a/jq", opts); err != nil {
		if strings.Contains(err.Error(), "dynamic loader") {
			t.Skipf("dynamic test binary; skipping: %v", err)
		}
		t.Fatalf("install a/jq: %v", err)
	}

	// Same source+image reinstall: allowed, but a same-digest no-op
	// per #5 idempotency (ErrAlreadyInstalled, exit-0 semantics).
	_, reinstallErr := a.PackageHandler.InstallPackage(ctx, hostAddr+"/a/jq", opts)
	if reinstallErr != nil && !strings.Contains(reinstallErr.Error(), "already installed") {
		t.Fatalf("reinstall a/jq should be allowed (no-op or success): %v", reinstallErr)
	}

	// Different source, same basename: refused with a suggestion.
	_, err := a.PackageHandler.InstallPackage(ctx, hostAddr+"/b/jq", opts)
	if err == nil {
		t.Fatal("collision should be refused")
	}
	if !strings.Contains(err.Error(), "--as") || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("error should refuse and suggest --as, got: %v", err)
	}

	// The original install is untouched.
	meta, err := a.LocalStore.GetMetadata("jq")
	if err != nil {
		t.Fatalf("original package must survive: %v", err)
	}
	if meta.Image != "a/jq" {
		t.Errorf("original package clobbered: image=%q", meta.Image)
	}

	// --as installs side by side.
	if _, err := a.PackageHandler.InstallPackage(ctx, hostAddr+"/b/jq", packagehandler.InstallOptions{AllowUnsigned: true, As: "jq-b"}); err != nil {
		t.Fatalf("install b/jq --as jq-b: %v", err)
	}
	if meta, err := a.LocalStore.GetMetadata("jq-b"); err != nil || meta.Image != "b/jq" {
		t.Fatalf("side-by-side install: meta=%+v err=%v", meta, err)
	}

	// Removing one leaves the other.
	if err := a.PackageHandler.RemovePackage("jq-b"); err != nil {
		t.Fatalf("remove jq-b: %v", err)
	}
	if _, err := a.LocalStore.GetMetadata("jq"); err != nil {
		t.Fatalf("jq must survive jq-b removal: %v", err)
	}
}

// Invalid --as names are rejected before any network work matters.
func TestInstallRejectsInvalidAsName(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")
	pushOneLayer(t, hostAddr, "jq", "latest", []byte("v1"), srv.Client().Transport)

	a := buildAppForRegistry(t, srv, hostAddr)
	for _, bad := range []string{"../evil", "a/b", ".hidden"} {
		_, err := a.PackageHandler.InstallPackage(context.Background(), "jq",
			packagehandler.InstallOptions{AllowUnsigned: true, As: bad})
		if err == nil {
			t.Errorf("As=%q should be rejected", bad)
		}
	}
}
