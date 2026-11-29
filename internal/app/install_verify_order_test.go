package app

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	gcrregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	gcrremote "github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/uhryniuk/dropzone/internal/config"
	"github.com/uhryniuk/dropzone/internal/hostintegration"
	"github.com/uhryniuk/dropzone/internal/localstore"
	"github.com/uhryniuk/dropzone/internal/packagehandler"
	"github.com/uhryniuk/dropzone/internal/registry"
)

// Regression tests for issue #3: verification must gate BEFORE extraction.
//
// InstallPackage previously pulled and extracted the full rootfs before
// running the signature gate, so a hostile image's extraction side
// effects landed even when verification then aborted the install. The
// flow is now: resolve descriptor (manifests only) → verify → create
// staging → extract. These tests discriminate by error message: a
// policy-gated hostile image must fail with the *verification* error,
// never with the extractor's "escapes extraction root" — proving the
// extractor never ran.

// hostileLayerBytes builds a layer tar whose content would escape the
// staging dir if extracted by a pre-#28 extractor: symlink to the parent
// of dest followed by a regular file through it.
func hostileLayerBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(tw.WriteHeader(&tar.Header{Name: "esc", Typeflag: tar.TypeSymlink, Linkname: "../outside"}))
	body := []byte("got out")
	must(tw.WriteHeader(&tar.Header{Name: "esc/pwned.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}))
	_, mustErr := tw.Write(body)
	must(mustErr)
	must(tw.Close())
	return buf.Bytes()
}

func pushHostileImage(t *testing.T, host, repo, tag string, transport http.RoundTripper) {
	t.Helper()
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(hostileLayerBytes(t))), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = runtime.GOOS
	cfg.Architecture = runtime.GOARCH
	cfg.Config.Entrypoint = []string{"/usr/bin/tool"}
	img, err = mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.ParseReference(host + "/" + repo + ":" + tag)
	if err != nil {
		t.Fatal(err)
	}
	if err := gcrremote.Write(ref, img, gcrremote.WithTransport(transport)); err != nil {
		t.Fatalf("push: %v", err)
	}
}

func buildAppWithPolicy(t *testing.T, srv *httptest.Server, hostAddr string, policy *config.CosignPolicy) *App {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := &config.Config{
		LocalStorePath:  filepath.Join(home, ".dropzone"),
		DefaultRegistry: "fake",
		Registries:      []config.RegistryConfig{{Name: "fake", URL: hostAddr, CosignPolicy: policy}},
	}
	store := localstore.New(cfg.LocalStorePath)
	if err := store.Init(); err != nil {
		t.Fatal(err)
	}
	integrator := hostintegration.New(cfg.LocalStorePath)
	client := registry.NewClient("").WithTransport(srv.Client().Transport)
	regMgr := registry.NewManager(cfg, func() error { return nil }, client, nil)

	a := &App{
		Config:          cfg,
		LocalStore:      store,
		HostIntegrator:  integrator,
		RegistryManager: regMgr,
	}
	a.PackageHandler = packagehandler.New(store, integrator, regMgr, nil)
	return a
}

// Policy-configured registry, unsigned image with hostile content: the
// install must abort with the *verification* error ("no signature
// bundle") — if extraction had run first, the error would be the
// extractor's escape rejection instead.
func TestVerifyGateRunsBeforeExtraction(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")

	pushHostileImage(t, hostAddr, "evil", "latest", srv.Client().Transport)

	a := buildAppWithPolicy(t, srv, hostAddr, &config.CosignPolicy{
		Issuer:        "https://token.actions.githubusercontent.com",
		IdentityRegex: "https://github.com/example/.*",
	})

	_, err := a.PackageHandler.InstallPackage(context.Background(), "evil", packagehandler.InstallOptions{})
	if err == nil {
		t.Fatal("install should have failed")
	}
	msg := err.Error()
	if !strings.Contains(msg, "no signature bundle") {
		t.Errorf("expected verification error (proving verify ran before extract), got: %v", msg)
	}
	if strings.Contains(msg, "escapes extraction root") {
		t.Errorf("extractor ran despite failing verification (order regression): %v", msg)
	}
}

// No-policy registry without --allow-unsigned: aborts at the policy
// check — the image is never resolved into layers, let alone extracted.
func TestNoPolicyAbortBeforeExtraction(t *testing.T) {
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")

	pushHostileImage(t, hostAddr, "evil", "latest", srv.Client().Transport)

	a := buildAppWithPolicy(t, srv, hostAddr, nil)

	_, err := a.PackageHandler.InstallPackage(context.Background(), "evil", packagehandler.InstallOptions{})
	if err == nil {
		t.Fatal("install should have failed")
	}
	if !strings.Contains(err.Error(), "no cosign policy") {
		t.Errorf("expected policy error, got: %v", err)
	}
}

// With --allow-unsigned the (unverified) image DOES get extracted.
// Pipeline behavior for the escape payload: mutate.Extract's layer replay
// drops entries traversing symlink paths (fileMap tombstoning), so the
// child entry never reaches extractTar — the symlink survives as a
// harmless leaf and the install then fails at shim validation (no real
// entrypoint in the rootfs). The assertion here is therefore: the install
// FAILS and nothing escapes to the attacker-targeted path.
func TestHostileImageEscapeBlockedWhenAllowed(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base) // staging lands in base; "../outside" -> base/outside
	srv := httptest.NewServer(gcrregistry.New())
	t.Cleanup(srv.Close)
	hostAddr := strings.TrimPrefix(srv.URL, "http://")

	pushHostileImage(t, hostAddr, "evil", "latest", srv.Client().Transport)

	a := buildAppWithPolicy(t, srv, hostAddr, nil)

	_, err := a.PackageHandler.InstallPackage(context.Background(), "evil", packagehandler.InstallOptions{AllowUnsigned: true})
	if err == nil {
		t.Fatal("hostile install should have failed")
	}
	if p := filepath.Join(base, "outside", "pwned.txt"); fileExists(p) {
		t.Fatalf("escape payload landed at %s", p)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
