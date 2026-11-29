package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	gcrregistry "github.com/google/go-containerregistry/pkg/registry"

	"github.com/uhryniuk/dropzone/internal/packagehandler"
)

// Regression for issue #5: reinstalling the same digest is a no-op.
// ErrAlreadyInstalled was declared but never returned — every install
// re-pulled and re-extracted the full rootfs.
func TestInstallSameDigestIsNoOp(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")
	pushOneLayer(t, hostAddr, "tool", "latest", []byte("v1"), srv.Client().Transport)

	a := buildAppForRegistry(t, srv, hostAddr)
	ctx := context.Background()
	opts := packagehandler.InstallOptions{AllowUnsigned: true}

	r1, err := a.PackageHandler.InstallPackage(ctx, "tool", opts)
	if err != nil {
		if strings.Contains(err.Error(), "dynamic loader") {
			t.Skipf("dynamic test binary; skipping: %v", err)
		}
		t.Fatalf("install 1: %v", err)
	}

	meta1, err := a.LocalStore.GetMetadata("tool")
	if err != nil {
		t.Fatal(err)
	}

	// Same digest again: ErrAlreadyInstalled, metadata untouched.
	_, err = a.PackageHandler.InstallPackage(ctx, "tool", opts)
	if err == nil {
		t.Fatal("second install should return ErrAlreadyInstalled")
	}
	if !strings.Contains(err.Error(), "already installed") {
		t.Errorf("error should identify idempotent no-op: %v", err)
	}
	meta2, _ := a.LocalStore.GetMetadata("tool")
	if !meta1.InstalledAt.Equal(meta2.InstalledAt) {
		t.Errorf("metadata should be untouched by a no-op install: %v vs %v", meta1.InstalledAt, meta2.InstalledAt)
	}
	_ = r1

	// Force bypasses the no-op.
	if _, err := a.PackageHandler.InstallPackage(ctx, "tool", packagehandler.InstallOptions{AllowUnsigned: true, Force: true}); err != nil {
		t.Fatalf("forced reinstall should proceed: %v", err)
	}
	meta3, _ := a.LocalStore.GetMetadata("tool")
	if meta3.InstalledAt.Equal(meta1.InstalledAt) {
		t.Error("forced reinstall should refresh InstalledAt")
	}
}

// Drift still reinstalls: same tag, new digest upstream → not a no-op.
func TestInstallAfterDriftReinstalls(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")
	pushOneLayer(t, hostAddr, "tool", "latest", []byte("v1"), srv.Client().Transport)

	a := buildAppForRegistry(t, srv, hostAddr)
	ctx := context.Background()
	opts := packagehandler.InstallOptions{AllowUnsigned: true}

	if _, err := a.PackageHandler.InstallPackage(ctx, "tool", opts); err != nil {
		if strings.Contains(err.Error(), "dynamic loader") {
			t.Skipf("dynamic test binary; skipping: %v", err)
		}
		t.Fatalf("install: %v", err)
	}

	pushOneLayer(t, hostAddr, "tool", "latest", []byte("v2-new-body"), srv.Client().Transport)
	if _, err := a.PackageHandler.InstallPackage(ctx, "tool", opts); err != nil {
		t.Fatalf("install after drift should proceed: %v", err)
	}
}
