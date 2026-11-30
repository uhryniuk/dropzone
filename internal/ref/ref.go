// Package ref implements reference parsing v2 (#13) — the executable
// form of the dz use syntax spec. Pure functions: no I/O, no manager
// dependency.
//
// Grammar:
//
//	[alias: | host[:port] | config-name/] image[/path] [@tag | @sha256:hex]
//	name[:tag]
//
// Split at the LAST '@' — unambiguous because '@' is already the OCI
// digest separator and never appears in image paths. The legacy v0.1
// colon form stays valid (property-tested byte-identical via
// internal/registry's golden fixtures). Aliases: ghcr: → ghcr.io,
// docker: → docker.io (single-segment images expand library/ per the
// ticket). The alias map is a package-level var — config-extensible
// later, not now (rule-of-two).
package ref

import (
	"errors"
	"fmt"
	"strings"
)

// Aliases maps shorthand registry prefixes to hosts.
var Aliases = map[string]string{
	"ghcr":   "ghcr.io",
	"docker": "docker.io",
}

// Errors for malformed references.
var (
	ErrEmptyRef    = errors.New("empty reference")
	ErrMissingAt   = errors.New("bare '@' — want image@tag or image@sha256:digest")
	ErrBadDigest   = errors.New("digest must be of the form sha256:<64 hex chars>")
	ErrMissingPart = errors.New("reference is missing an image or version part")
)

// ParsedRef is the decomposition of one reference string.
type ParsedRef struct {
	// RegistryHint is "" for the default registry, a host
	// ("ghcr.io", "localhost:5000"), or a configured registry name
	// ("chainguard") — resolution decides which, by the same rules as
	// v0.1 (host-shaped = ephemeral registry, otherwise config lookup).
	RegistryHint string
	// Image is the image path within the registry, aliases expanded
	// and docker library/ applied.
	Image string
	// Tag defaults to "latest"; "" when Digest is set (a pin has no
	// tag — v0.1 semantics preserved).
	Tag string
	// Digest is the sha256 pin, or "".
	Digest string
	// Explicit reports whether the user named a version (@tag, @digest,
	// :tag). dz use distinguishes "pin what I said" from "track latest".
	Explicit bool
}

// ParseRef parses one reference string.
func ParseRef(input string) (*ParsedRef, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return nil, ErrEmptyRef
	}

	p := &ParsedRef{Tag: "latest"}

	// Version: split at the LAST '@'.
	if i := strings.LastIndex(s, "@"); i >= 0 {
		image, version := s[:i], s[i+1:]
		if image == "" || version == "" {
			return nil, ErrMissingAt
		}
		if strings.HasPrefix(version, "sha256:") {
			if !isDigest(version) {
				return nil, fmt.Errorf("%w: %q", ErrBadDigest, version)
			}
			p.Digest = version
			p.Tag = "" // a pin has no tag (v0.1 semantics)
		} else {
			p.Tag = version
		}
		p.Explicit = true
		s = image
	}

	// Alias prefixes (ghcr:, docker:) — checked BEFORE the legacy
	// colon-tag split, because the alias's own colon would otherwise be
	// mistaken for a tag separator ("docker:jq" would parse as image
	// "docker", tag "jq").
	for alias, host := range Aliases {
		if !strings.HasPrefix(s, alias+":") {
			continue
		}
		rest := s[len(alias)+1:]
		if rest == "" || rest == "/" || strings.HasPrefix(rest, "/") {
			return nil, fmt.Errorf("%w: %q", ErrMissingPart, input)
		}
		// Tag suffix on the path (docker:jq:1.7 — the alias colon is
		// consumed; the LAST colon with no slash after it is a tag).
		if i := strings.LastIndex(rest, ":"); i >= 0 && !strings.Contains(rest[i+1:], "/") {
			tag := rest[i+1:]
			if tag != "" {
				rest = rest[:i]
				p.Tag = tag
				p.Explicit = true
			}
		}
		p.RegistryHint = host
		if host == "docker.io" && !strings.Contains(rest, "/") {
			rest = "library/" + rest
		}
		p.Image = rest
		return p, nil
	}

	// Legacy colon tag form (v0.1): the right side must look like a
	// tag (no slash); "localhost:5000/x" keeps its port because the
	// text after the colon contains "/".
	if i := strings.LastIndex(s, ":"); i >= 0 && !strings.Contains(s[i+1:], "/") {
		tag := s[i+1:]
		if tag != "" {
			s = s[:i]
			p.Tag = tag
			p.Explicit = true
		}
	}

	// Registry hint: first path segment, if any.
	slash := strings.Index(s, "/")
	var image string
	switch {
	case slash < 0:
		image = s // short form — default registry, no expansion
	case slash == 0:
		return nil, fmt.Errorf("%w: %q", ErrMissingPart, input)
	default:
		head := s[:slash]
		image = s[slash+1:]
		// Host-shaped (dot/port) or a configured registry name —
		// the resolver disambiguates, identical to v0.1.
		p.RegistryHint = head
	}
	if image == "" {
		return nil, fmt.Errorf("%w: %q", ErrMissingPart, input)
	}
	p.Image = image
	return p, nil
}

// isDigest reports whether s is sha256: followed by exactly 64 lowercase
// hex chars.
func isDigest(s string) bool {
	const prefix = "sha256:"
	if len(s) != len(prefix)+64 || !strings.HasPrefix(s, prefix) {
		return false
	}
	for _, c := range s[len(prefix):] {
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return false
		}
	}
	return true
}
