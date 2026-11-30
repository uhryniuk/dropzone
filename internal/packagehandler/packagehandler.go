package packagehandler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/uhryniuk/dropzone/internal/cosign"
	"github.com/uhryniuk/dropzone/internal/hostintegration"
	"github.com/uhryniuk/dropzone/internal/localstore"
	"github.com/uhryniuk/dropzone/internal/registry"
	"github.com/uhryniuk/dropzone/internal/shim"
	"github.com/uhryniuk/dropzone/internal/util"
)

// ErrAlreadyInstalled is returned by Install when the resolved digest
// matches the currently-installed digest. Not a hard failure; CLI surfaces
// it as a friendly "nothing to do".
var ErrAlreadyInstalled = errors.New("package already installed at this digest")

// PackageHandler orchestrates install, remove, and list. The phases it
// composes are:
//
//	registry.Manager  (pull + platform select)         [phase 1-2]
//	cosign.Verifier   (signature + policy)             [phase 4]
//	shim.Build        (validate + stage + wrapper)     [phase 3]
//	localstore        (persistent state)               [phase 3]
//	hostintegration   (wrapper file + bin dir)         [phase 3]
//
// Attestation fetch (SBOM/SLSA/vuln) lands after verification in phase 5.
type PackageHandler struct {
	store      *localstore.LocalStore
	integrator *hostintegration.HostIntegrator
	registries *registry.Manager
	verifier   *cosign.Verifier
	out        io.Writer
	// retention is "keep_previous" (default) or "keep_all". See Config.Retention.
	retention string
}

// SetRetention configures digest-dir retention ("keep_previous" or
// "keep_all"). Empty or unknown values default to keep_previous.
func (h *PackageHandler) SetRetention(mode string) {
	switch mode {
	case "keep_all":
		h.retention = "keep_all"
	default:
		h.retention = "keep_previous"
	}
}

// New constructs a PackageHandler. The registry manager and verifier are
// optional in tests that don't exercise the network or signature paths.
func New(store *localstore.LocalStore, integrator *hostintegration.HostIntegrator, registries *registry.Manager, verifier *cosign.Verifier) *PackageHandler {
	return &PackageHandler{
		store:      store,
		integrator: integrator,
		registries: registries,
		verifier:   verifier,
		out:        os.Stdout,
	}
}

// InstallOptions captures install-time flags.
type InstallOptions struct {
	// AllowUnsigned skips signature verification. Only honored when the
	// source registry has no cosign policy configured; a registry WITH a
	// policy that fails verification cannot be bypassed (that flag is for
	// missing policies, not failed ones).
	AllowUnsigned bool
	// As overrides the local package name (the wrapper name under
	// ~/.dropzone/bin). Defaults to the image path's basename. Used to
	// install two same-named tools from different sources side by side.
	As string
	// Force re-installs even when the resolved digest matches the
	// currently installed one.
	Force bool
	// Passthrough gates the apple-container transport for linux-only
	// images on darwin (#56). "ask" (default) prompts via
	// PassthroughConfirm; "never" keeps the honest platform error;
	// "always" routes without prompting. Empty = ask.
	Passthrough PassthroughMode
	// PassthroughConfirm is the ask-mode prompt (TTY-backed in the app
	// layer). Nil/absent + "ask" = decline (non-interactive safety).
	PassthroughConfirm func() bool
}

// PassthroughPermitted applies the mode + confirm callback.
func (o InstallOptions) PassthroughPermitted() bool {
	switch o.Passthrough {
	case PassthroughAlways:
		return true
	case PassthroughNever:
		return false
	default:
		return o.PassthroughConfirm != nil && o.PassthroughConfirm()
	}
}

type InstallResult struct {
	Name              string
	Tag               string
	Digest            string
	Registry          string
	Platform          string
	Entrypoint        []string
	BinaryPath        string
	SignatureVerified bool
	Signer            string
	Issuer            string
	Attestations      *cosign.Attestations
}

// InstallPackage performs the end-to-end install for a user-typed ref.
//
// Phase 4 wiring: between Pull and shim.Build we now fetch a Sigstore
// signature bundle from the registry and run it through the cosign
// verifier with the registry's configured policy. Failure modes:
//
//   - Registry has a policy + bundle present + verification succeeds
//     → install proceeds, metadata records the verified identity.
//   - Registry has a policy + bundle missing → abort with a clear "no
//     signature for this image" error.
//   - Registry has a policy + bundle present + verification fails →
//     abort. --allow-unsigned does not bypass this; failed verification
//     of a policy-signed image is a hard "do not install" signal.
//   - Registry has no policy + --allow-unsigned passed → install
//     proceeds, recorded as unsigned in metadata.
//   - Registry has no policy + --allow-unsigned NOT passed → abort,
//     telling the user to add a policy or pass --allow-unsigned.
func (h *PackageHandler) InstallPackage(ctx context.Context, ref string, opts InstallOptions) (*InstallResult, error) {
	resolved, err := h.registries.Resolve(ref)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", ref, err)
	}
	util.LogInfo("Resolving %s -> %s/%s:%s", ref, resolved.Registry.Name, resolved.Image, resolved.Tag)

	// Resolve the descriptor FIRST (manifest + config reads only, no
	// layer fetches, no filesystem writes) so the signature gate runs
	// before any registry-controlled content touches disk. DESIGN.md §6
	// order: verify (step 4) precedes pull/extract (step 5).
	util.LogInfo("Resolving image descriptor...")
	res, err := h.registries.Client().ResolveDescriptor(ctx, resolved)
	if err != nil {
		err = annotatePullError(err, resolved.Registry.URL)
		if errors.Is(err, registry.ErrNoMatchingPlatform) &&
			util.HostOS() == "darwin" && opts.PassthroughPermitted() && ContainerRuntimeAvailable() {
			// Linux-only image on darwin + Apple's runtime present +
			// user permitted the transport → the apple-container
			// materializer (#56). Native installs for darwin-entry
			// images are unchanged and always preferred.
			util.LogInfo("linux-only image; routing through the apple-container transport (per config)")
			return h.InstallPassthrough(ctx, ref, opts)
		}
		if errors.Is(err, registry.ErrNoMatchingPlatform) {
			err = fmt.Errorf("%w\n  (the image ships no %s entry — dropzone installs only platform-matching images; no emulation)",
				err, util.HostPlatform())
			if util.HostOS() == "darwin" && ContainerRuntimeAvailable() {
				err = fmt.Errorf("%w\n  tip: this image can run via the apple-container transport — set passthrough_mode: always (or re-run to be asked, once confirmed)", err)
			}
		}
		return nil, fmt.Errorf("resolve descriptor: %w", err)
	}
	info := res.Info

	// Package name: explicit --as wins; otherwise the basename of the
	// image path, not the full path. Otherwise an install of
	// "dilly/crane" would try to write ~/.dropzone/bin/dilly/crane which
	// has a directory in it.
	pkgName := opts.As
	if pkgName == "" {
		pkgName = resolved.Image
		if i := strings.LastIndex(pkgName, "/"); i >= 0 {
			pkgName = pkgName[i+1:]
		}
	}
	if err := validatePackageName(pkgName); err != nil {
		return nil, fmt.Errorf("--as %q: %w", opts.As, err)
	}
	// Name collision: same local name from a DIFFERENT source silently
	// clobbers the wrapper and orphans the old install. Refuse and
	// suggest --as (same source+image is a reinstall/update — allowed).
	// Checked before pulling so a refused install costs nothing.
	// Force bypasses: the reconciler's use/sync path is an explicit,
	// diff-printed switch (#16) — old digest dirs are retained and
	// rollback stays available, so nothing is silently orphaned.
	if existing, err := h.store.GetMetadata(pkgName); err == nil && !opts.Force {
		existingImage := existing.Image
		if existingImage == "" {
			existingImage = existing.Name
		}
		if existing.Registry != resolved.Registry.Name || existingImage != resolved.Image {
			return nil, fmt.Errorf(
				"package name %q already exists (%s/%s). "+
					"Install under a different name: dz install %s --as %s-%s",
				pkgName, existing.Registry, existingImage, ref, pkgName, resolved.Registry.Name)
		}
		// Idempotency: same source, same resolved digest → nothing to do.
		// (Reconciliation contract: apply on satisfied state = no-op.)
		installedDigest := existing.IndexDigest
		if installedDigest == "" {
			installedDigest = existing.Digest // legacy v0.1 metadata
		}
		if installedDigest == info.Digest && !opts.Force {
			return nil, fmt.Errorf("%w (use --force to reinstall)", ErrAlreadyInstalled)
		}
	}

	// Verification: hard gate before any content lands on disk.
	// Binds the tag-resolved digest (info.Digest); bundle lookup falls
	// back to the platform-child digest (info.ChildDigest) for
	// publishers that sign per-platform (Chainguard convention).
	verifyResult, err := h.verifyImage(ctx, resolved, info.Digest, info.ChildDigest, opts)
	if err != nil {
		return nil, err
	}

	// Staging lives UNDER the local store, not the OS temp dir: same
	// filesystem as packages/<name>/ guarantees shim.Build's rename is
	// atomic (no cross-device copy fallback), and environments with no
	// writable /tmp (FROM-scratch containers) still work — the store
	// tree already exists via LocalStore.Init.
	tmpRoot := filepath.Join(h.store.BasePath(), "tmp")
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return nil, fmt.Errorf("create staging root: %w", err)
	}
	staging, err := os.MkdirTemp(tmpRoot, "install-*")
	if err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()

	// Attestation fetch: best-effort, only meaningful for verified
	// signatures (otherwise the attestations have no trust root). Failure
	// here never blocks the install; we just skip the surfacing.
	var atts *cosign.Attestations
	if verifyResult.verified {
		raws, ferr := h.registries.Client().FetchAttestations(ctx, *resolved, info.Digest, info.ChildDigest)
		if ferr == nil {
			atts = cosign.SummarizeAttestations(raws)
		}
	}

	util.LogInfo("Pulling image layers...")
	if err := h.registries.Client().ExtractImage(res, staging); err != nil {
		return nil, fmt.Errorf("pull: %w", annotatePullError(err, resolved.Registry.URL))
	}
	util.LogInfo("Unpacking to package directory...")
	result, err := shim.Build(shim.BuildInput{
		Name:            pkgName,
		Digest:          info.Digest,
		PackagesDir:     h.store.PackagesPath(),
		StagingDir:      staging,
		ImageEntrypoint: info.Entrypoint,
	}, util.HostOS(), util.HostArch())
	if err != nil {
		return nil, fmt.Errorf("shim build: %w", err)
	}

	digestDir := digestDirFromResult(info.Digest)

	meta := localstore.PackageMetadata{
		Name:              pkgName,
		Image:             resolved.Image,
		Tag:               resolved.Tag,
		PinnedDigest:      resolved.Digest,
		Digest:            info.Digest,
		IndexDigest:       info.Digest,
		ChildDigest:       info.ChildDigest,
		Registry:          resolved.Registry.Name,
		Entrypoint:        info.Entrypoint,
		Platform:          info.Platform,
		InstalledAt:       time.Now().UTC(),
		SignatureVerified: verifyResult.verified,
		Signer:            verifyResult.signer,
		Attestations:      atts,
	}
	if err := h.store.StoreMetadata(meta, digestDir); err != nil {
		return nil, fmt.Errorf("store metadata: %w", err)
	}
	if err := h.store.SetCurrent(pkgName, digestDir); err != nil {
		return nil, fmt.Errorf("set current symlink: %w", err)
	}
	if err := h.integrator.InstallWrapper(pkgName, result.WrapperContent); err != nil {
		return nil, fmt.Errorf("install wrapper: %w", err)
	}

	// Retention: keep current + the most recent prior digest dir (so
	// dz rollback always has a candidate); prune older ones. Never runs
	// for keep_all.
	if h.retention != "keep_all" {
		if pruned, err := h.pruneOldDigestDirs(pkgName, digestDir); err != nil {
			// Pruning is best-effort hygiene; never fail the install.
			util.LogDebug("prune %s: %v", pkgName, err)
		} else if pruned > 0 {
			util.LogInfo("Pruned %d old digest dir(s) for %s", pruned, pkgName)
		}
	}

	util.LogInfo("Installed %s (digest %s)", pkgName, info.Digest)
	return &InstallResult{
		Name:              pkgName,
		Tag:               resolved.Tag,
		Digest:            info.Digest,
		Registry:          resolved.Registry.Name,
		Platform:          info.Platform,
		Entrypoint:        info.Entrypoint,
		BinaryPath:        h.integrator.BinPath() + "/" + pkgName,
		SignatureVerified: verifyResult.verified,
		Signer:            verifyResult.signer,
		Issuer:            verifyResult.issuer,
		Attestations:      atts,
	}, nil
}

// verifyOutcome is the cosign verification step's result. Internal to
// the package handler; collapses both "verified successfully" and
// "skipped because allowed unsigned" into one shape with a flag.
type verifyOutcome struct {
	verified bool
	signer   string
	issuer   string
}

// verifyImage decides whether the install can proceed based on the
// registry's policy, the available signature bundle, and the user's
// --allow-unsigned choice. See InstallPackage doc for the truth table.
//
// indexDigest is the tag-resolved digest (canonical identity); childDigest
// is the platform-specific digest (may equal indexDigest for
// single-platform images). The signature bundle is looked up against the
// index digest first and the child digest as fallback; verification binds
// against whichever digest the bundle was found for.
func (h *PackageHandler) verifyImage(ctx context.Context, ref *registry.ResolvedRef, indexDigest, childDigest string, opts InstallOptions) (verifyOutcome, error) {
	policy := ref.Registry.CosignPolicy

	// Registry has no policy: install only with explicit user opt-in.
	if policy == nil {
		if !opts.AllowUnsigned {
			return verifyOutcome{}, fmt.Errorf(
				"registry %q has no cosign policy configured. "+
					"Add one in ~/.dropzone/config/config.yaml, pass --allow-unsigned for one install, "+
					"or set always_allow_unsigned: true in the config to stop being prompted",
				ref.Registry.Name)
		}
		util.LogInfo("Skipping signature verification (registry has no policy, --allow-unsigned)")
		return verifyOutcome{verified: false}, nil
	}

	// Registry has a policy: fetch the bundle and verify. Failure to find
	// a bundle is a hard error -- a policy says "this registry's images
	// must be signed". Fetch happens before the verifier's TUF init so a
	// missing bundle doesn't pay the trusted-root cost.
	util.LogInfo("Fetching signature bundle...")
	bundleJSON, err := h.registries.Client().FetchBundle(ctx, *ref, indexDigest, childDigest)
	if err != nil {
		if errors.Is(err, registry.ErrBundleNotFound) {
			return verifyOutcome{}, fmt.Errorf(
				"no signature bundle for %s@%s. The image is unsigned or this registry doesn't carry signatures here",
				ref.Image, indexDigest)
		}
		return verifyOutcome{}, fmt.Errorf("fetch bundle: %w", err)
	}

	if h.verifier == nil {
		return verifyOutcome{}, errors.New("cosign verifier not configured")
	}

	boundDigest := bundleJSON.BoundDigest
	if boundDigest == "" {
		boundDigest = indexDigest
	}

	util.LogInfo("Verifying signature against %s policy...", ref.Registry.Name)
	cp := cosign.Policy{
		Issuer:        policy.Issuer,
		IdentityRegex: policy.IdentityRegex,
	}
	var res *cosign.Result
	switch {
	case bundleJSON.Legacy != nil:
		// Cosign legacy signature: Rekor inclusion proof in the bundle
		// annotation, signature/cert in sibling annotations, payload in
		// the layer blob. Convert into a Sigstore protobuf bundle and
		// verify through the same code path. The payload binding is
		// checked against the digest the bundle was found for.
		res, err = h.verifier.VerifyLegacy(cosign.LegacyParts{
			Bundle:         bundleJSON.Legacy.Bundle,
			SignatureB64:   bundleJSON.Legacy.SignatureB64,
			CertificatePEM: bundleJSON.Legacy.CertificatePEM,
			Payload:        bundleJSON.Legacy.Payload,
		}, boundDigest, cp)
	case len(bundleJSON.Modern) > 0:
		res, err = h.verifier.Verify(bundleJSON.Modern, boundDigest, cp)
	default:
		return verifyOutcome{}, fmt.Errorf("bundle fetch returned no payload")
	}
	if err != nil {
		// Do not fall through to --allow-unsigned. A policy that fails
		// is the strongest possible "do not install" signal.
		return verifyOutcome{}, fmt.Errorf("verification failed: %w", err)
	}

	util.LogInfo("Signature verified: %s", res.Signer)
	return verifyOutcome{
		verified: true,
		signer:   res.Signer,
		issuer:   res.Issuer,
	}, nil
}

// RemovePackage unshims the wrapper and deletes the package directory.
// Order matters: wrapper first so a failed file-delete can't leave a
// runnable shim pointing at a half-removed package.
func (h *PackageHandler) RemovePackage(name string) error {
	if _, err := h.store.GetMetadata(name); err != nil {
		if errors.Is(err, localstore.ErrNotInstalled) {
			return fmt.Errorf("%s: not installed", name)
		}
		return err
	}
	if err := h.integrator.RemoveWrapper(name); err != nil {
		return fmt.Errorf("remove wrapper: %w", err)
	}
	if err := h.store.RemovePackage(name); err != nil {
		return fmt.Errorf("remove package files: %w", err)
	}
	return nil
}

// ListInstalled returns metadata for every currently-active installation.
func (h *PackageHandler) ListInstalled() ([]localstore.PackageMetadata, error) {
	return h.store.ListInstalled()
}

// digestDirFromResult mirrors shim.digestToDirName (colons → dashes).
func digestDirFromResult(digest string) string {
	out := make([]byte, 0, len(digest))
	for i := 0; i < len(digest); i++ {
		c := digest[i]
		if c == ':' || c == '/' {
			out = append(out, '-')
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// annotatePullError adds a Chainguard-specific hint when the registry
// returns FORBIDDEN against cgr.dev. The seeded default registry is
// docker.io/chainguard (anonymous pulls work); cgr.dev is reachable
// only after `chainctl auth login` + `chainctl auth configure-docker`
// writes credentials Docker's keychain reads. The hint helps users
// who add cgr.dev as an additional registry and hit the 403 token
// failure with no clue about why.
func annotatePullError(err error, registryURL string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if !strings.Contains(strings.ToLower(msg), "forbidden") {
		return err
	}
	if !strings.Contains(registryURL, "cgr.dev") {
		return err
	}
	return fmt.Errorf( //nolint:staticcheck // multi-line user hint; punctuation intentional
		"%w\n\n"+
			"Chainguard's catalog requires a free login. If you have chainctl installed:\n"+
			"    chainctl auth login\n"+
			"    chainctl auth configure-docker\n"+
			"Then re-run dz install. Sessions are short-lived; if you've authenticated before, run those two commands again to refresh.",
		err)
}

// pruneOldDigestDirs removes digest directories beyond the retention
// window: current (excluded by caller naming it) plus the single most
// recent prior dir (by metadata InstalledAt). Returns the count pruned.
func (h *PackageHandler) pruneOldDigestDirs(pkgName, currentDir string) (int, error) {
	dirs, err := h.store.ListDigestDirs(pkgName)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		dir  string
		when time.Time
	}
	keep := map[string]bool{currentDir: true}
	var priors []candidate
	for _, d := range dirs {
		if d == currentDir {
			keep[d] = true
			continue
		}
		when := time.Time{}
		if m, err := h.store.GetMetadataForDigestDir(pkgName, d); err == nil {
			when = m.InstalledAt
		}
		priors = append(priors, candidate{dir: d, when: when})
	}
	if len(priors) <= 1 {
		return 0, nil
	}
	sort.Slice(priors, func(i, j int) bool { return priors[i].when.After(priors[j].when) })
	keep[priors[0].dir] = true // most recent prior survives for rollback
	pruned := 0
	for _, c := range priors[1:] {
		if keep[c.dir] {
			continue
		}
		if err := h.store.RemoveDigestDir(pkgName, c.dir); err != nil {
			return pruned, err
		}
		pruned++
	}
	return pruned, nil
}

// validatePackageName rejects local package names that would break the
// bin-dir layout or PATH resolution: path separators, emptiness, and
// dot-prefixed hidden names.
func validatePackageName(name string) error {
	if name == "" {
		return errors.New("package name is empty")
	}
	if strings.ContainsAny(name, "/\\") {
		return errors.New("package name must not contain path separators")
	}
	if name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return errors.New("package name must not be dot-prefixed")
	}
	return nil
}
