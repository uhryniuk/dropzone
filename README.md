# Dropzone

[![CI](https://github.com/uhryniuk/dropzone/actions/workflows/test.yml/badge.svg)](https://github.com/uhryniuk/dropzone/actions/workflows/test.yml)
[![Release](https://img.shields.io/github/v/release/uhryniuk/dropzone)](https://github.com/uhryniuk/dropzone/releases)
[![License: GPL v3](https://img.shields.io/badge/License-GPLv3-blue.svg)](LICENSE)
![Platforms](https://img.shields.io/badge/platforms-linux%20%7C%20macOS-informational)

A package manager for CLI tools that live in signed container images — like `brew install`, except the bits carry cryptographic proof of who built them, updates catch silent CVE-patch rebuilds of the same tag, and **nothing the publisher wrote ever executes on your machine**. Single static Go binary; no container runtime required at install time or after.

## Status

**v0.2** — install/verify/unpack/update/rollback feature-complete on Linux (first-class) and macOS (parity). Next: a declarative core — `dz use jq@1.7` mise-style pinning, a committable `dz.yaml` manifest with `dz sync` — see [Roadmap](#roadmap).

## Install

**One-liner** (fetches the latest release, sha256-verifies it, installs to `/usr/local/bin` — falls back to `~/.local/bin` when that's not writable; never sudos from a pipe):

```sh
curl -fsSL https://raw.githubusercontent.com/uhryniuk/dropzone/main/install.sh | sh
```

**Self-hosted mirror** (point `DZ_DOWNLOAD_URL` at your own release host — Gitea release attachments work; pass an explicit version):

```sh
curl -fsSL https://git.greatape.dev/dilly/dz/raw/branch/main/install.sh \
  | DZ_DOWNLOAD_URL="https://git.greatape.dev/dilly/dz-media" sh -s -- v0.2.0
```

**Release tarball** (manual, for air-gapped machines — `install.sh` rides in every archive):

```sh
tar xzf dropzone_*_$(uname -s | tr A-Z a-z)_$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/').tar.gz
sudo mv dz /usr/local/bin/
```

**From source** (Go 1.25+):

```sh
git clone https://github.com/uhryniuk/dropzone
cd dropzone && go build -o dz ./cmd/dropzone
sudo mv dz /usr/local/bin/
```

## Quick tour

```sh
# One-time PATH setup — appends a marked block to your shell rc.
# Install never touches your rc files on its own.
dz path setup

# Install the seeded fixture. dz-smoke is dropzone's own signed image
# (ghcr.io/uhryniuk/dz-smoke — dropzone itself), signed by this repo's
# CI. It proves the whole pipeline on first run: real GHCR pull, real
# Fulcio cert, real Rekor inclusion proof, policy pinned to this repo.
dz install dz-smoke
# Installed dz-smoke latest (sha256:9a4be2c07f11…)
#   Registry: ghcr.io/uhryniuk/dz-smoke
#   Platform: linux/arm64
#   Binary:   /home/you/.dropzone/bin/jq
#   Signed by: https://github.com/uhryniuk/dropzone/.github/workflows/fixture.yml@refs/tags/v0.2.0
#   Issuer:    https://token.actions.githubusercontent.com

# Use it like any other tool. The binary is the publisher's own —
# unpacked with its bundled libraries, not rewritten.
dz-smoke version
# dropzone v0.2.0 (commit 55037a9, built 2026-11-29)

# See everything you have and exactly where the bits came from.
dz list
# NAME      TAG      DIGEST         SOURCE                  SIGNED  INSTALLED
# dz-smoke  latest   sha256:9a4be2… ghcr.io/uhryniuk/dz-smoke yes   2026-11-29 05:12

# Check upstream: same-tag digest drift (CVE-patch rebuilds of e.g.
# `latest` or `3.7` — the thing traditional package managers miss)
# plus newer tags. Nothing changes until you confirm.
dz update
# NAME   INSTALLED              AVAILABLE              REASON
# dz-smoke latest (sha256:9a4be2…) up to date           -

# A rebuild breaks your tooling? The previous digest is always retained.
dz rollback jq
# Rolled dz-smoke back to latest (sha256:9a4be2c07f11…)

# Pin an exact digest when you want reproducibility over freshness.
dz install ghcr.com/your-org/your-tool@sha256:ab12cd34…
# Installed your-tool  (sha256:ab12cd34…)

# Health check: orphan wrappers, broken links, packages without
# wrappers, PATH problems.
dz doctor
# Everything looks fine.

# Done with a tool? Wrapper and unpacked rootfs both go.
dz remove jq
```

Targets accept short names (`dz-smoke`), configured-registry names (`chainguard/python`), hostname URLs without prior setup (`gitea.example.com/owner/repo`), and digest pins (`img@sha256:…`).

## How it works

```
 dz install chainguard/python    # chainctl-authenticated users
 ┌──────────────────┐
 │ resolve ref      │ jq → registry/image/tag → tag-resolved digest
 └────────┬─────────┘
          ▼
 ┌──────────────────┐   per-registry cosign policy
 │ VERIFY SIGNATURE │   (issuer + identity regex) — FAIL CLOSED
 └────────┬─────────┘   no valid signature ⇒ no install
          ▼
 ┌──────────────────┐
 │ unpack rootfs    │ ~/.dropzone/packages/jq/<digest>/rootfs/
 └────────┬─────────┘   image's own loader + libraries come along
          ▼
 ┌──────────────────┐
 │ write wrapper    │ ~/.dropzone/bin/jq (POSIX sh)
 └──────────────────┘   invokes entrypoint from the rootfs,
                        library paths pointed at the bundle
```

- **Verification happens before any content touches disk.** Manifests are read; layers are fetched only after the signature checks out.
- **The publisher's binary is byte-exact.** No patchelf, no ELF rewriting — the wrapper invokes the image's own dynamic loader (`--library-path` into the rootfs) on Linux; macOS uses system dyld with `DYLD_FALLBACK_LIBRARY_PATH`.
- **Each install is a complete closure.** The whole rootfs unpacks into a digest-named directory; `current` is a symlink, so updates are an atomic flip and rollback is free.
- **Dropzone never executes publisher code.** No install scripts, no hooks, no postinst. Install is: verify signature → unpack bytes → write a wrapper. That's the whole program.

## The security model, plainly

- **Fail closed.** A registry with a policy *must* verify. `--allow-unsigned` only permits registries with no policy configured — never a failed verification — and the choice is recorded in the package metadata.
- **You configure the trust.** Each registry carries a cosign keyless policy (OIDC issuer + identity regex). The seed pins Chainguard's build identity; your registries pin yours (templates for GitHub/GitLab/Google Actions identities included).
- **A signature proves who built it, not what it does.** Provenance, not behavior analysis. Attached SBOM / SLSA provenance / vulnerability-scan attestations are surfaced at install time to help you judge.
- **Updates are reviewed, never silent.** `dz update` shows old digest → new digest per package and asks.

## Registries

The default seed is **`dz-smoke`** — dropzone's own signed fixture on GHCR, signed keylessly by this repo's CI under a pinned identity. First-run verification therefore depends on nothing third-party. (Historical note: the v0.1 seed was Chainguard's public catalog; Chainguard has since auth-gated its Docker Hub mirrors and cgr.dev free tier, which broke anonymous first-run installs — the chainguard entry stays configured for users with a `chainctl` login.) Real-world sources are one command away:

```sh
# GHCR — public images pull anonymously; private needs a PAT (read:packages)
dz install ghcr.io/your-org/your-tool@v1.2.0
echo "$GITHUB_TOKEN" | dz login ghcr.io -u your-handle --password-stdin

# Any spec-compliant registry (Gitea, Harbor, registry:2), with a policy:
dz add registry mycorp registry.mycorp.example/signed \
    --template github \
    --identity-regex 'https://github.com/mycorp/.*'

# Or explicitly opt out per install:
dz install registry.mycorp.example/signed/tool --allow-unsigned
```

Auth chains dropzone's own store (`~/.dropzone/auth.json`, mode 0600) into Docker's config and credential helpers, so `docker login` keeps working.

## Use it as a Docker base image

Dropzone doubles as a base image for installing verified tools at build time:

```dockerfile
FROM ghcr.io/uhryniuk/dropzone:latest
RUN dz install jq
RUN dz install ripgrep
ENTRYPOINT ["jq"]
```

Everything `dz install` puts at `/root/.dropzone/bin` is on `PATH`; the shimmed tools keep running against their bundled rootfs even though dropzone itself plays no further part.

## CLI

| Command | Behavior |
| --- | --- |
| `dz install <ref>` | Resolve → verify → unpack → shim. Flags: `--as <name>` (local name; collisions from different sources are refused, not clobbered), `--allow-unsigned`, `--force`. |
| `dz list [--json]` | Installed packages: tag, digest, source, signed state. |
| `dz update [name]` | Same-tag rebuild detection + newer tags (semver-aware); prompts before applying. `--check` report-only, `--all --yes` batch. |
| `dz rollback <name>` | Flip to the previous digest (retained by policy). |
| `dz remove <name>` | Unshim + delete the package tree. |
| `dz tags <image> [--all]` | Installable tags; cosign sidecar tags hidden by default. |
| `dz search [term]` | Registry catalog — only where registries expose `/v2/_catalog` (Gitea, Harbor; not Docker Hub/GHCR, which say so and point you at `dz tags`). |
| `dz add/remove registry`, `dz list registries` | Manage sources and their cosign policies. |
| `dz login/logout <registry>` | Private-registry credentials. |
| `dz path [setup\|unset]` | PATH integration (the only way dropzone touches shell rc files). |
| `dz doctor [--fix]` | Reconcile drift between expected and on-disk state. |
| `dz purge [--yes]` | Remove everything dropzone owns. Refuses `/`. |
| `dz version` | Build identity (version, commit, date). |

## Platforms

| | amd64 | arm64 |
| --- | --- | --- |
| **Linux** | ✅ first-class | ✅ first-class |
| **macOS** | ✅ | ✅ |

Behavior is identical on both platforms; only wrapper internals differ (Linux uses the image's own dynamic loader; macOS uses system dyld). Linux is the priority target — Docker builds and CI lead there.

**The darwin-container reality, stated plainly:** the container ecosystem builds for Linux exclusively — containers are a Linux runtime artifact, and no darwin container runtime exists anywhere, so effectively no public images ship `darwin/*` entries. Dropzone doesn't need a runtime (it unpacks and runs the binary natively), so it consumes darwin entries happily — the seed fixture ships them — and org registries can publish darwin variants of internal tools for mixed Mac/Linux fleets. Public catalogs: expect the clear platform error.

## Roadmap

- **Declarative core (v0.3)** — `dz use jq@1.7` / `dz use ghcr:org/img@v2` (mise-style pinning of source *and* version), a hand-editable `dz.yaml` desired-state manifest with a generated `dz.lock.yaml` (resolved digests, per-host), and `dz sync` to reconcile anywhere — including `RUN dz sync` in Dockerfiles. The schema and reconciler are designed; see the [tracking issue](https://github.com/uhryniuk/dropzone/issues/26).
- **Project-local manifests (v0.4)** — repo-scoped toolsets, machine-checked linux/darwin parity.
- **Later**: multi-binary images via labels, attestation-based install policies, layer dedup across packages.

## Limitations, stated honestly

- One binary per image (the entrypoint).
- The unpacked binary runs against your **host's** `/etc`, `/proc`, `/tmp` — no isolation by design. Absolute paths baked into binaries (CA bundles, tzdata) resolve against the host.
- Full-image unpack costs disk. Each package carries its own closure; retention keeps `current` + one previous digest.
- `dz search` needs `/v2/_catalog`, which the big public registries disable.

## Where state lives

```
~/.dropzone/
├── bin/                 per-package wrapper scripts
├── packages/<name>/
│   ├── current          symlink → active digest dir
│   └── <digest>/rootfs/ + metadata.json (signer, digests, attestations)
├── cache/               catalog/tag cache (1h TTL)
├── config/config.yaml   registries + policies
└── auth.json            private-registry credentials (0600)
```

## Development

```sh
go build ./... && go test -race -count=1 ./...
golangci-lint run ./...
```

CI (Linux + macOS): gofmt, `go vet`, `golangci-lint`, race-enabled tests. Releases are gated on all of it, plus a post-submit smoke job that installs, verifies, and drift-checks a real Chainguard image on every push to `main`. PRs: atomic, one concern, linked to an issue.

## Documentation

[DESIGN.md](DESIGN.md) (architecture) · [docs/](docs/) (feature docs) · [BACKBURNER.md](BACKBURNER.md) (deferred work, with rationale)

## License

[GPL-3.0](LICENSE)
