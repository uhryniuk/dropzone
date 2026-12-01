package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	gcrremote "github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/uhryniuk/dropzone/internal/util"
)

// Client is a thin wrapper over google/go-containerregistry providing the
// OCI distribution operations dropzone needs. Stateless — safe to share.
//
// Authentication uses a chained keychain: dropzone's own ~/.dropzone/auth.json
// is checked first, and misses fall through to authn.DefaultKeychain which
// reads ~/.docker/config.json and any Docker credential helpers the user
// already has configured. Users can choose either path (or both).
type Client struct {
	// opts lets tests inject a custom RoundTripper via WithTransport.
	opts []gcrremote.Option
}

// NewClient builds a Client whose keychain reads credentials from
// authFilePath first, then from the Docker default keychain. An empty
// authFilePath disables the dropzone tier; tests pass "" so they only
// exercise anonymous access against their local test registries.
func NewClient(authFilePath string) *Client {
	return &Client{
		opts: []gcrremote.Option{
			gcrremote.WithAuthFromKeychain(NewChainedKeychain(authFilePath)),
		},
	}
}

// WithTransport replaces the default HTTP transport on the Client. Intended
// for test doubles (httptest.Server) — production code should leave it alone.
func (c *Client) WithTransport(rt http.RoundTripper) *Client {
	newOpts := append([]gcrremote.Option(nil), c.opts...)
	newOpts = append(newOpts, gcrremote.WithTransport(rt))
	return &Client{opts: newOpts}
}

// Catalog lists repositories advertised by the registry's /v2/_catalog
// endpoint. Registries that disable the endpoint (404, 401, or 405) return
// ErrCatalogUnavailable so the CLI can surface a clear "use `dz tags`
// instead" message.
func (c *Client) Catalog(ctx context.Context, r *Registry) ([]string, error) {
	reg, err := name.NewRegistry(registryHost(r.URL))
	if err != nil {
		return nil, fmt.Errorf("invalid registry URL %q: %w", r.URL, err)
	}

	names, err := gcrremote.Catalog(ctx, reg, c.opts...)
	if err != nil {
		if isCatalogAuth(err) {
			return nil, ErrCatalogAuth
		}
		if isCatalogUnavailable(err) {
			return nil, ErrCatalogUnavailable
		}
		return nil, fmt.Errorf("catalog %s: %w", r.Name, err)
	}

	// If the registry's URL includes a namespace prefix (e.g.,
	// "docker.io/chainguard"), filter and strip it so the returned names
	// are relative to the registry as configured.
	prefix := namespacePrefix(r.URL)
	if prefix == "" {
		return names, nil
	}
	var out []string
	for _, n := range names {
		if strings.HasPrefix(n, prefix+"/") {
			out = append(out, strings.TrimPrefix(n, prefix+"/"))
		}
	}
	return out, nil
}

// Tags lists tags for an image within a registry.
func (c *Client) Tags(ctx context.Context, r *Registry, image string) ([]string, error) {
	ref := r.URL + "/" + image
	repo, err := name.NewRepository(ref)
	if err != nil {
		return nil, fmt.Errorf("invalid repository %q: %w", ref, err)
	}
	tags, err := gcrremote.List(repo, append(c.opts, gcrremote.WithContext(ctx))...)
	if err != nil {
		return nil, fmt.Errorf("list tags for %s: %w", ref, err)
	}
	return tags, nil
}

// Digest resolves an image+tag to its current digest.
func (c *Client) Digest(ctx context.Context, r *Registry, image, tag string) (string, error) {
	full := r.URL + "/" + image + ":" + tag
	ref, err := name.ParseReference(full)
	if err != nil {
		return "", fmt.Errorf("invalid reference %q: %w", full, err)
	}
	desc, err := gcrremote.Get(ref, append(c.opts, gcrremote.WithContext(ctx))...)
	if err != nil {
		return "", fmt.Errorf("get manifest for %s: %w", full, err)
	}
	return desc.Digest.String(), nil
}

// ImageInfo is the subset of image metadata dropzone needs post-pull.
type ImageInfo struct {
	// Digest is the tag-resolved digest of the image: for a manifest list,
	// the index digest; for a single-platform manifest, that manifest's
	// digest. This is the canonical identity of what the user asked to
	// install — it's what signature verification binds to (the ecosystem
	// convention: `cosign sign image:tag` signs the tag-resolved digest),
	// what update checks compare against, and what metadata records as
	// the installed digest.
	Digest string
	// ChildDigest is the platform-specific manifest digest that was
	// extracted (equal to Digest for single-platform images). Some
	// publishers (Chainguard) sign each platform child in addition to the
	// index; bundle and attestation lookups fall back to this digest when
	// the index digest has no sidecar.
	ChildDigest string
	// Entrypoint is the image config's Entrypoint[]. Empty if the image
	// declared none.
	Entrypoint []string
	// Platform is the "os/arch" of the pulled image. Always matches the
	// host platform by construction.
	Platform string
}

// ErrNoMatchingPlatform means the manifest list did not contain an entry
// matching the host's OS and architecture. The error message names the
// platforms the image did offer so users know what went wrong.
var ErrNoMatchingPlatform = errors.New("image has no matching platform for host")

// ResolvedImage is the light-weight result of resolving a reference:
// the tag-resolved digest, the platform child, the image config's
// entrypoint, and the internal handle needed to extract content later.
// Produced by ResolveDescriptor (manifest/config reads only — no layer
// fetches, no filesystem writes); consumed by ExtractImage after
// signature verification has passed.
type ResolvedImage struct {
	Info ImageInfo
	img  v1.Image
}

// IndexDescriptor is the platform-neutral resolution result for the
// apple-container transport: the canonical (tag-resolved index) digest
// plus whether the list contains a linux/arm64 child — the platform the
// macOS VM executes. No layer fetches, nothing written to disk.
type IndexDescriptor struct {
	IndexDigest   string
	HasLinuxArm64 bool
	Entrypoint    []string // from the linux/arm64 child config, when readable
	// ExposedPorts is the linux/arm64 child config's EXPOSE set
	// ("80", "443") — the lane-B port contract (#57: 1:1 same-port to
	// the host, fail-if-taken, no remapping).
	ExposedPorts []string
}

// ResolveIndexDescriptor resolves the reference to its index digest and
// checks linux/arm64 availability WITHOUT selecting a host platform
// child (the darwin host has none — that is the point of the
// transport). Verified-before-pull applies unchanged: the caller
// verifies the index digest, then the runtime pulls exactly that digest.
func (c *Client) ResolveIndexDescriptor(ctx context.Context, ref *ResolvedRef) (*IndexDescriptor, error) {
	full := ref.FullReference()
	parsed, err := name.ParseReference(full)
	if err != nil {
		return nil, fmt.Errorf("parse reference %q: %w", full, err)
	}
	opts := append([]gcrremote.Option(nil), c.opts...)
	opts = append(opts, gcrremote.WithContext(ctx))

	desc, err := gcrremote.Get(parsed, opts...)
	if err != nil {
		return nil, fmt.Errorf("fetch descriptor %s: %w", full, err)
	}
	out := &IndexDescriptor{IndexDigest: desc.Digest.String()}

	index, err := desc.ImageIndex()
	if err != nil {
		// Not a manifest list (single-platform image): the runtime can
		// still run it; arm64 presence is assumed (runtime reports).
		return out, nil
	}
	manifest, err := index.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("read index manifest: %w", err)
	}
	for _, m := range manifest.Manifests {
		if m.Platform != nil && m.Platform.OS == "linux" && m.Platform.Architecture == "arm64" {
			out.HasLinuxArm64 = true
			// Read the child's CONFIG only (no layers) for EXPOSE +
			// Entrypoint: the lane-B port contract and identity.
			if child, err := index.Image(m.Digest); err == nil {
				if cfgFile, err := child.ConfigFile(); err == nil {
					for port := range cfgFile.Config.ExposedPorts {
						// EXPOSE entries carry a "/tcp" (or "/udp")
						// protocol suffix — strip it: the lane-B
						// contract maps TCP port numbers 1:1.
						if i := strings.Index(port, "/"); i >= 0 {
							port = port[:i]
						}
						out.ExposedPorts = append(out.ExposedPorts, port)
					}
					out.Entrypoint = cfgFile.Config.Entrypoint
				}
			}
			break
		}
	}
	sortPorts(out.ExposedPorts)
	return out, nil
}

// sortPorts numeric-sorts port strings ("443" < "8080"); non-numeric
// (shouldn't happen for EXPOSE) sort last, lexicographically.
func sortPorts(ports []string) {
	sort.Slice(ports, func(i, j int) bool {
		pi, pj := portNum(ports[i]), portNum(ports[j])
		if pi != pj {
			return pi < pj
		}
		return ports[i] < ports[j]
	})
}

func portNum(p string) int {
	n, err := strconv.Atoi(p)
	if err != nil {
		return 1 << 30
	}
	return n
}

// ResolveDescriptor resolves a reference to its tag-resolved digest and
// platform child WITHOUT fetching layers or writing anything to disk.
// Only manifests and the image config are read (into memory). This is
// the pre-verification half of Pull: callers verify the returned digests
// before calling ExtractImage.
func (c *Client) ResolveDescriptor(ctx context.Context, ref *ResolvedRef) (*ResolvedImage, error) {
	if err := util.SupportedPlatform(); err != nil {
		return nil, err
	}

	full := ref.FullReference()
	parsed, err := name.ParseReference(full)
	if err != nil {
		return nil, fmt.Errorf("parse reference %q: %w", full, err)
	}

	opts := append([]gcrremote.Option(nil), c.opts...)
	opts = append(opts, gcrremote.WithContext(ctx))

	desc, err := gcrremote.Get(parsed, opts...)
	if err != nil {
		return nil, fmt.Errorf("fetch descriptor %s: %w", full, err)
	}
	// The tag-resolved digest is the canonical identity of this install.
	// All downstream bookkeeping (verification binding, metadata, update
	// comparisons) keys off it — never off the platform child digest.
	topDigest := desc.Digest.String()

	img, platform, childDigest, err := c.resolveImage(desc, opts)
	if err != nil {
		return nil, err
	}

	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, fmt.Errorf("image config: %w", err)
	}

	return &ResolvedImage{
		Info: ImageInfo{
			Digest:      topDigest,
			ChildDigest: childDigest,
			Entrypoint:  cfg.Config.Entrypoint,
			Platform:    platform,
		},
		img: img,
	}, nil
}

// ExtractImage flattens the resolved image's layers into stagingDir.
// Callers MUST have verified the image's signature (against
// ResolvedImage.Info.Digest) before calling this — this is the step
// that lets registry-controlled bytes touch the filesystem.
func (c *Client) ExtractImage(res *ResolvedImage, stagingDir string) error {
	rc := mutate.Extract(res.img)
	defer func() { _ = rc.Close() }()
	if err := extractTar(rc, stagingDir); err != nil {
		return fmt.Errorf("extract rootfs: %w", err)
	}
	return nil
}

// Pull resolves a reference and extracts it in one step. Convenience
// wrapper over ResolveDescriptor + ExtractImage for tests and for
// callers that don't gate on verification. InstallPackage deliberately
// does NOT use this — see the install flow (verify before extract).
func (c *Client) Pull(ctx context.Context, ref *ResolvedRef, stagingDir string) (*ImageInfo, error) {
	res, err := c.ResolveDescriptor(ctx, ref)
	if err != nil {
		return nil, err
	}
	if err := c.ExtractImage(res, stagingDir); err != nil {
		return nil, err
	}
	info := res.Info
	return &info, nil
}

// resolveImage turns a descriptor (which may be a manifest list or a
// single-platform image) into a v1.Image matching the host platform, along
// with the platform string we selected and the digest of the specific
// manifest the image content came from (the platform child for index
// images; the manifest itself for single-platform images).
func (c *Client) resolveImage(desc *gcrremote.Descriptor, opts []gcrremote.Option) (v1.Image, string, string, error) {
	hostOS, hostArch := util.HostOS(), util.HostArch()

	if desc.MediaType.IsIndex() {
		idx, err := desc.ImageIndex()
		if err != nil {
			return nil, "", "", fmt.Errorf("read manifest list: %w", err)
		}
		manifest, err := idx.IndexManifest()
		if err != nil {
			return nil, "", "", fmt.Errorf("read manifest list body: %w", err)
		}

		var (
			match     *v1.Hash
			available []string
		)
		for i := range manifest.Manifests {
			m := manifest.Manifests[i]
			if m.Platform == nil {
				continue
			}
			// Skip attestation-only entries (Docker/BuildKit emits
			// "unknown/unknown" attestation manifests alongside real
			// images). These are not installable rootfs images.
			if m.Platform.OS == "unknown" || m.Platform.Architecture == "unknown" {
				continue
			}
			entry := m.Platform.OS + "/" + m.Platform.Architecture
			if m.Platform.Variant != "" {
				entry += "/" + m.Platform.Variant
			}
			available = append(available, entry)
			if m.Platform.OS == hostOS && m.Platform.Architecture == hostArch {
				d := m.Digest
				match = &d
				break
			}
		}
		if match == nil {
			return nil, "", "", fmt.Errorf("%w: host %s/%s, image offers: %s",
				ErrNoMatchingPlatform, hostOS, hostArch, strings.Join(available, ", "))
		}
		img, err := idx.Image(*match)
		if err != nil {
			return nil, "", "", fmt.Errorf("fetch platform image: %w", err)
		}
		return img, hostOS + "/" + hostArch, match.String(), nil
	}

	// Single-platform image: verify platform and return. The child digest
	// equals the tag-resolved digest here.
	img, err := desc.Image()
	if err != nil {
		return nil, "", "", fmt.Errorf("read image: %w", err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, "", "", fmt.Errorf("read image config: %w", err)
	}
	if cfg.OS != hostOS || cfg.Architecture != hostArch {
		return nil, "", "", fmt.Errorf("%w: host %s/%s, image is %s/%s",
			ErrNoMatchingPlatform, hostOS, hostArch, cfg.OS, cfg.Architecture)
	}
	return img, cfg.OS + "/" + cfg.Architecture, desc.Digest.String(), nil
}

// registryHost strips any namespace suffix from a URL (docker.io/chainguard → docker.io).
func registryHost(url string) string {
	if i := strings.Index(url, "/"); i >= 0 {
		return url[:i]
	}
	return url
}

// namespacePrefix returns the portion of the URL after the host, or empty.
func namespacePrefix(url string) string {
	if i := strings.Index(url, "/"); i >= 0 {
		return strings.TrimSuffix(url[i+1:], "/")
	}
	return ""
}

// isCatalogUnavailable maps registry responses that mean "no catalog here"
// to a single sentinel. 404 is the common modern answer (Docker Hub, GHCR),
// 401/403 happen on registries that gate the endpoint behind a scope the
// default token doesn't have, and 405 shows up on some proxy setups.
// isCatalogUnavailable: 404/405 = the endpoint genuinely isn't there
// (Docker Hub, GHCR). 401/403 = it exists but wants credentials — see
// isCatalogAuth; self-hosted registries (Gitea, Harbor) commonly gate
// the catalog behind auth while still serving it to logged-in users.
func isCatalogUnavailable(err error) bool {
	var te *transport.Error
	if errors.As(err, &te) {
		switch te.StatusCode {
		case http.StatusNotFound, http.StatusMethodNotAllowed:
			return true
		}
	}
	return false
}

func isCatalogAuth(err error) bool {
	var te *transport.Error
	if errors.As(err, &te) {
		switch te.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return true
		}
	}
	return false
}
