// Package registry is dropzone's client for OCI distribution registries.
//
// The Manager owns the configured list of registries and answers catalog,
// tags, digest, and pull requests against them. The Client talks the /v2/
// API via google/go-containerregistry directly; the Cache layers short-TTL
// caching over catalog and tag responses.
//
// Phase 1 implements discovery (catalog, tags, digest) and the registry
// management surface. Pull is stubbed here and lands in Phase 2.
package registry

import (
	"errors"
	"regexp"
)

// Registry is the runtime representation of a configured registry.
type Registry struct {
	Name         string
	URL          string
	CosignPolicy *CosignPolicy
	// Enabled mirrors the soft state from config (default true). False =
	// excluded from sweeps; explicit installs still work.
	Enabled bool
}

// CosignPolicy pins the Sigstore signer for a registry.
type CosignPolicy struct {
	Issuer        string
	IdentityRegex string
}

// ResolvedRef is the output of Manager.Resolve. It identifies the source
// registry, the image path within that registry, and the requested tag.
type ResolvedRef struct {
	Registry *Registry
	Image    string
	// Tag is the requested tag; empty for digest-pinned references.
	Tag string
	// Digest is set when the reference pinned a digest
	// ("img@sha256:...") instead of a tag. Mutually exclusive with Tag.
	Digest string
}

// FullReference returns the reference string suitable for passing to
// go-containerregistry (e.g., "docker.io/chainguard/jq:latest", or the
// digest form "docker.io/chainguard/jq@sha256:...").
func (r ResolvedRef) FullReference() string {
	if r.Digest != "" {
		return r.Registry.URL + "/" + r.Image + "@" + r.Digest
	}
	return r.Registry.URL + "/" + r.Image + ":" + r.Tag
}

// digestRefPattern matches a digest-pinned reference suffix
// ("sha256:<64 hex>").
var digestRefPattern = regexp.MustCompile(`^sha256:[0-9a-fA-F]{64}$`)

// IsDigestRef reports whether s is a digest reference ("sha256:...").
func IsDigestRef(s string) bool {
	return digestRefPattern.MatchString(s)
}

// Errors returned from the registry package.
var (
	// ErrCatalogUnavailable means the registry responded to /v2/_catalog
	// with a status that indicates the endpoint is disabled or not
	// supported (404, 401, 405). The correct CLI response is to tell the
	// user to use `dz tags <image>` for a known image instead.
	ErrCatalogUnavailable = errors.New("registry does not expose /v2/_catalog")

	// ErrCatalogAuth means /v2/_catalog exists but rejected the request
	// for lack of credentials (401/403). Distinct from Unavailable so
	// the CLI can say "log in" instead of "not supported" — Gitea and
	// other self-hosted registries gate the catalog behind auth while
	// still exposing it to logged-in users.
	ErrCatalogAuth = errors.New("registry catalog requires authentication")

	// ErrRegistryNotFound means a reference named a registry that is not
	// configured.
	ErrRegistryNotFound = errors.New("registry not configured")

	// ErrEmptyRef is returned by Manager.Resolve for an empty string.
	ErrEmptyRef = errors.New("empty reference")
)
