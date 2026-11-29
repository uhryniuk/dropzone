package app

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	gcrregistry "github.com/google/go-containerregistry/pkg/registry"

	"github.com/uhryniuk/dropzone/internal/packagehandler"
)

// Regression for issue #8: digest dirs beyond current + one previous are
// pruned after each install (rollback candidate retained), unless
// retention is keep_all.
func countDigestDirs(t *testing.T, a *App, name string) int {
	t.Helper()
	dirs, err := a.LocalStore.ListDigestDirs(name)
	if err != nil {
		t.Fatal(err)
	}
	return len(dirs)
}

func TestRetentionPrunesOldDigestDirs(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")

	a := buildAppForRegistry(t, srv, hostAddr)
	a.PackageHandler.SetRetention("keep_previous")
	ctx := context.Background()
	opts := packagehandler.InstallOptions{AllowUnsigned: true}

	markers := []string{"v1", "v2", "v3", "v4"}
	for i, m := range markers {
		pushOneLayer(t, hostAddr, "tool", "latest", []byte(m), srv.Client().Transport)
		if _, err := a.PackageHandler.InstallPackage(ctx, "tool", opts); err != nil {
			if strings.Contains(err.Error(), "dynamic loader") {
				t.Skipf("dynamic test binary; skipping: %v", err)
			}
			t.Fatalf("install %d: %v", i, err)
		}
	}

	// 4 installs, keep_previous → current + 1 previous = 2 dirs.
	if got := countDigestDirs(t, a, "tool"); got != 2 {
		t.Errorf("digest dirs after 4 installs = %d, want 2", got)
	}

	// Rollback still has its candidate.
	if _, err := a.PackageHandler.Rollback("tool"); err != nil {
		t.Errorf("rollback must survive pruning: %v", err)
	}
}

func TestRetentionKeepAllAccumulates(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")

	a := buildAppForRegistry(t, srv, hostAddr)
	a.PackageHandler.SetRetention("keep_all")
	ctx := context.Background()
	opts := packagehandler.InstallOptions{AllowUnsigned: true}

	for _, m := range []string{"v1", "v2", "v3"} {
		pushOneLayer(t, hostAddr, "tool", "latest", []byte(m), srv.Client().Transport)
		if _, err := a.PackageHandler.InstallPackage(ctx, "tool", opts); err != nil {
			if strings.Contains(err.Error(), "dynamic loader") {
				t.Skipf("dynamic test binary; skipping: %v", err)
			}
			t.Fatalf("install: %v", err)
		}
	}
	if got := countDigestDirs(t, a, "tool"); got != 3 {
		t.Errorf("keep_all: digest dirs = %d, want 3", got)
	}
}
