package packagehandler

// Apple-container transport (#56, #57): macOS execution of linux-only
// images through Apple's first-party `container` runtime.
// docs/design/apple-container-execution.md is normative; DESIGN.md §7.2.
//
// Lane A (this file): per-call passthrough for stateless CLI tools —
// `container run --rm image@<pinned-digest>` with cwd/HOME mounts and
// uid mapping. The provenance chain survives the boundary: dz verifies
// the INDEX digest first (verify-before-pull; no platform child is ever
// fetched by dz), then the wrapper pins that digest so the runtime
// pulls exactly the verified bytes.

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/uhryniuk/dropzone/internal/localstore"
	"github.com/uhryniuk/dropzone/internal/registry"
	"github.com/uhryniuk/dropzone/internal/shim"
	"github.com/uhryniuk/dropzone/internal/util"
)

// TransportAppleContainer is the transport marker stored in metadata.
const TransportAppleContainer = "apple-container"

// ContainerRuntimeAvailable reports whether Apple's container CLI is
// present. Feature-detected, never a hard dependency (DESIGN §7.2).
func ContainerRuntimeAvailable() bool {
	_, err := exec.LookPath("container")
	return err == nil
}

// PassthroughMode gates linux-only installs on darwin.
type PassthroughMode string

const (
	PassthroughAsk    PassthroughMode = "ask"    // confirm per install (default)
	PassthroughAlways PassthroughMode = "always" // route without prompting
	PassthroughNever  PassthroughMode = "never"  // honest platform error, unchanged
)

// InstallPassthrough installs a linux-only image for execution via the
// apple-container runtime: verify index digest → metadata (no rootfs —
// the runtime owns the image store) → current symlink → wrapper.
func (h *PackageHandler) InstallPassthrough(ctx context.Context, ref string, opts InstallOptions) (*InstallResult, error) {
	resolved, err := h.registries.Resolve(ref)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", ref, err)
	}

	idx, err := h.registries.Client().ResolveIndexDescriptor(ctx, resolved)
	if err != nil {
		return nil, fmt.Errorf("resolve index descriptor: %w", err)
	}
	if !idx.HasLinuxArm64 {
		return nil, fmt.Errorf("%w: the image ships no linux/arm64 entry — the apple-container VM cannot run it", registry.ErrNoMatchingPlatform)
	}

	// Lane B port contract (#57 §7.5, deliberately rigid): ports come
	// from EXPOSE only, map 1:1 to the same host port, and an occupied
	// host port FAILS THE INSTALL naming the port. No remapping, no
	// fallbacks — nothing says "there is a runner" like a surprise 8081.
	if len(idx.ExposedPorts) > 0 {
		if err := checkHostPortsFree(idx.ExposedPorts); err != nil {
			return nil, err
		}
	}

	// Verify-before-pull, at the index level: the signature on the
	// index covers every child the runtime might pull for it.
	if _, err := h.verifyImage(ctx, resolved, idx.IndexDigest, "", opts); err != nil {
		return nil, err
	}

	pkgName := opts.As
	if pkgName == "" {
		pkgName = resolved.Image
		if i := strings.LastIndex(pkgName, "/"); i >= 0 {
			pkgName = pkgName[i+1:]
		}
	}

	digestDirName := filepath.Base(strings.ReplaceAll(idx.IndexDigest, ":", "-"))
	meta := localstoreMetadataForPassthrough(pkgName, resolved, idx.IndexDigest, opts)
	meta.Ports = idx.ExposedPorts
	if len(idx.Entrypoint) > 0 {
		meta.Entrypoint = idx.Entrypoint
	}

	// The digest dir must exist for metadata + the current symlink; it
	// holds metadata.json only — no rootfs, the runtime owns the image
	// bytes (that is the transport's whole point).
	if err := util.CreateDirIfNotExist(h.store.PackageDir(pkgName)); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(h.store.PackageDir(pkgName), digestDirName), 0o755); err != nil {
		return nil, err
	}

	if err := h.store.StoreMetadata(meta, digestDirName); err != nil {
		return nil, err
	}
	if err := h.store.SetCurrent(pkgName, digestDirName); err != nil {
		return nil, err
	}

	// Digest-pinned reference: registry URL + image + @digest — no tag
	// (the pin IS the identity; the runtime pulls exactly these bytes).
	fullRef := resolved.Registry.URL + "/" + resolved.Image
	wrapper := GeneratePassthroughWrapper(pkgName, fullRef, idx.IndexDigest, idx.ExposedPorts)
	if err := h.integrator.InstallWrapper(pkgName, wrapper); err != nil {
		return nil, err
	}

	util.LogInfo("Installed %s @ %s via apple-container (digest-pinned; dz verified the index)", pkgName, idx.IndexDigest)
	return &InstallResult{
		Name:              pkgName,
		Tag:               resolved.Tag,
		Digest:            idx.IndexDigest,
		Registry:          resolved.Registry.Name,
		SignatureVerified: meta.SignatureVerified,
		Signer:            meta.Signer,
	}, nil
}

// GeneratePassthroughWrapper renders the passthrough wrapper. Lane A
// (no ports): stateless CLI, per-call run. Lane B (EXPOSE non-empty):
// the same per-call run publishes each EXPOSEd port 1:1 to the host
// (--publish host=container, fail-if-taken enforced by the runtime at
// start) and intercepts a leading --detach to background via dz start.
// transport= marker keeps repair/audit transport-aware.
func GeneratePassthroughWrapper(name, fullRef, digest string, ports []string) string {
	marker := fmt.Sprintf("%s %s %s transport=%s", shim.Marker, name, digest, TransportAppleContainer)

	var publish string
	if len(ports) > 0 {
		// -p host:container with the SAME number both sides. If the
		// host port is occupied the runtime refuses and the user sees
		// the exact port — no remapping ever.
		var flags strings.Builder
		for _, p := range ports {
			fmt.Fprintf(&flags, " -p %s:%s", p, p)
		}
		publish = flags.String()

		// Dev-server lifecycle (#57): foreground default (Ctrl+C stops
		// it, npm-run-dev model); leading --detach backgrounds via the
		// persistent container managed by dz start/stop.
		return fmt.Sprintf(`#!/bin/sh
%s
if [ "$1" = "--detach" ]; then shift; exec dz start %s; fi
exec container run --rm --user "$(id -u):$(id -g)" \
  -v "$PWD:$PWD" -w "$PWD" \
  -v "$HOME:$HOME" \%s
  %s@%s "$@"
`, marker, name, publish, fullRef, digest)
	}

	return fmt.Sprintf(`#!/bin/sh
%s
exec container run --rm --user "$(id -u):$(id -g)" \
  -v "$PWD:$PWD" -w "$PWD" \
  -v "$HOME:$HOME" \
  %s@%s "$@"
`, marker, fullRef, digest)
}

// checkHostPortsFree fails the install naming any occupied port — the
// exact error the design demands ("stop the occupying process").
// macOS/BSD allow a wildcard bind to coexist with a specific-address
// bind, so both :port and 127.0.0.1:port are probed.
func checkHostPortsFree(ports []string) error {
	var taken []string
	for _, p := range ports {
		taken_ := false
		for _, addr := range []string{":" + p, "127.0.0.1:" + p} {
			n, err := net.Listen("tcp", addr)
			if err != nil {
				taken_ = true
				break
			}
			_ = n.Close()
		}
		if taken_ {
			taken = append(taken, p)
		}
	}
	if len(taken) > 0 {
		return fmt.Errorf("port %s in use on this host — stop the occupying process (no remapping: EXPOSE ports bind 1:1)",
			strings.Join(taken, ", "))
	}
	return nil
}

// registryURLFor resolves the registry URL for stored metadata (falls
// back to the stored name, which equals the host for host-named
// registries — the transport's only case today).
func (h *PackageHandler) registryURLFor(meta localstore.PackageMetadata) string {
	if reg, err := h.registries.Get(meta.Registry); err == nil && reg.URL != "" {
		return reg.URL
	}
	return meta.Registry
}

// wrapperIsPassthrough reports whether an existing wrapper was written
// for the apple-container transport.
func wrapperIsPassthrough(content string) bool {
	return strings.Contains(content, "transport="+TransportAppleContainer)
}

// repairPassthrough rewrites the wrapper for a passthrough package from
// its metadata (no entrypoint identification — the runtime owns the
// image config; no pull).
func (h *PackageHandler) repairPassthrough(name string) error {
	meta, err := h.store.GetMetadata(name)
	if err != nil {
		return err
	}
	target, err := h.store.CurrentDigestDir(name)
	if err != nil {
		return err
	}
	digest := meta.IndexDigest
	if digest == "" {
		digest = meta.Digest
	}
	full := h.registryURLFor(*meta) + "/" + meta.Image
	if err := h.store.SetCurrent(name, filepath.Base(target)); err != nil {
		return err
	}
	return h.integrator.InstallWrapper(name, GeneratePassthroughWrapper(name, full, digest, meta.Ports))
}

// localstoreMetadataForPassthrough builds the stored metadata for a
// passthrough package. No Entrypoint — the runtime owns the image
// config; wrapper regeneration keys off transport + digest.
func localstoreMetadataForPassthrough(pkgName string, resolved *registry.ResolvedRef, indexDigest string, opts InstallOptions) localstore.PackageMetadata {
	now := time.Now().UTC()
	meta := localstore.PackageMetadata{
		Name:        pkgName,
		Image:       resolved.Image,
		Tag:         resolved.Tag,
		Digest:      indexDigest,
		IndexDigest: indexDigest,
		Registry:    resolved.Registry.Name,
		Platform:    "linux/arm64 (apple-container)",
		Transport:   TransportAppleContainer,
		InstalledAt: now,
	}
	if resolved.Digest != "" {
		meta.PinnedDigest = resolved.Digest
	}
	return meta
}
