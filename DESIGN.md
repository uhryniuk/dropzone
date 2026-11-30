# Dropzone Design Document — v2

**Status: NORMATIVE.** This document is the product/design contract. PRs cite
its sections in their Verification field. Changes are core-review (operator
approval required). Supersedes the v0.1 document (git history).

---

## 1. Identity

**Dropzone is mise-style ergonomics for container-native tools, with supply-chain teeth.**

- **mise-style:** `dz use jq` in a project directory installs `jq` and records
  it in that project's `dz.yaml`. Tools follow you per-project; `dz.yaml` is
  git-shareable so a team's toolchain is a file, not tribal knowledge.
- **container-native:** packages ARE OCI images — the format every publisher
  already ships. No repackaging, no custom format, no publisher participation
  required.
- **supply-chain teeth:** every install verifies a Sigstore signature against
  a per-source identity policy and records exactly which digest was verified.
  Fail-closed.

The one-line pitch: **"brew install, but what you run is exactly what the
publisher signed."**

## 2. Niche

Four target users:

1. **Linux-first developers** who live in registries already and want
   verified tools without Docker wrappers around every command.
2. **Teams on GHCR** who publish internal tooling as images and want
   distribution with identity verification — their registry becomes their
   package repository, unchanged.
3. **Dockerfile/CI builds** that want `dz install tool && dz lock` to make
   toolchains reproducible in pipelines.
4. **Image-based-OS users** (bootc/Flatfox-style hosts) where the host IS a
   registry artifact and layer-native tool installation is natural.

**What we are not:** not docker (we don't run containers at use time for
native packages), not brew/apt (we install publisher images, not distro
closures — OS-closure management is bootc's job), not mise itself (mise
manages versioned upstream binaries; dz manages OCI-native packages with
verification). We are never an OS package manager: our unit is the image,
not the dependency closure.

## 3. Pillars (non-negotiable)

1. **No solver.** A reference names one source and one tag/digest. When two
   registries offer the same basename, the user's config decides (explicit
   default pointer, explicit `registry/name` syntax) — never an algorithm.
   Rejected: apt-style pin priorities, conda channel priorities, podman-style
   first-match short-name resolution for installs (list-order-dependent
   installs read as ambiguity).
2. **No package scripts.** We never execute publisher code. No install
   hooks, no postinstall, no `setup.sh` from images. The unpacker is the
   only surface that touches image bytes (hardened: symlink-escape
   rejection, lexical resolution — see #2/#3 regressions).
3. **Fail-closed verification.** Signature verification against a per-source
   policy is the default. Unsigned installs require explicit
   `--allow-unsigned` and are recorded. Policy-pinned sources hard-fail even
   with `AlwaysAllowUnsigned` config.
4. **User-controlled pins.** Floating tags and hard digest pins are both
   first-class. Drift detection reports; it never silently mutates. `dz
   update` acts only when invoked.
5. **Declarative state.** `dz.yaml` (desired, hand-editable, shareable) +
   `dz.lock.yaml` (resolved, generated, host-local). The imperative CLI
   writes these files; there is no separate hidden state of record for
   manifest-managed packages.
6. **No daemon.** dz is a static binary that talks `/v2/` and exits. No
   background service, no watcher, no agent.
7. **One materializer.** v1 ships exactly one materializer (binary
   unpack-to-rootfs + wrapper). The seam exists (§6) but stays
   single-implementation until a second materializer's real requirements
   exist (rule-of-two — operator guardrail). No generic machinery.

## 4. Model: desired vs resolved state

Two adjacent files, both written by the CLI:

**`dz.yaml` — desired state** (hand-editable, git-shareable,
platform-agnostic):

```yaml
schema_version: 1
packages:
  jq:                       # key = wrapper name (PATH name); uniqueness enforced
    type: binary            # default; materializer seam reserved (only binary in v1)
    source: chainguard/jq
    tag: latest             # floating…  OR  digest: sha256:… (hard pin; mutually exclusive)
    require_signed: true    # default; recorded audit trail
  tool:
    source: ghcr:myorg/tool
    tag: v1.2.3
    as: tool                # alias when source basename ≠ key (explicit, never auto-derived)
```

**`dz.lock.yaml` — resolved state** (generated, host-local):

```yaml
entries:
  jq:
    index_digest: sha256:6ff4…   # what the tag resolved to; what was verified
    child_digest: sha256:13d0…   # platform-specific — why the lock is host-local
    platform: linux/arm64
    verified_by: chainguard
    installed_at: 2026-11-28T19:00:00Z
```

Normative schema and store rules (#14): strict `KnownFields` parsing (unknown
fields error — schema drift is loud), duplicate package keys error, exact-one
of tag/digest, `schema_version` gate (reject >1), atomic writes (tmp +
rename), round-trip stability (Load→Save produces stable, minimal diffs —
hand edits to unrelated entries are never rewritten).

**Digest identity (binding decision):** the tag-resolved **index digest is
the canonical identity** everywhere — list, lock, update comparison, policy
audit. The platform-child digest is recorded alongside (lock/metadata) and
used as a bundle-fetch fallback (Chainguard's per-platform signing). A
same-tag rebuild is drift, not identity.

### 4.1. The reconciler

`dz sync` (and every flow that converges state) runs the **blessed order**:

1. **Resolve** every manifest entry → concrete registry/image/tag/digest.
2. **Verify** everything that will be installed or updated (verify-before-
   pull: manifest+bundle verification precedes any blob fetch).
3. **Materialize adds** (new packages).
4. **Materialize changes** (drifted floating tags, tag rebuilds).
5. **Remove orphans** (in lock/store but not in the manifest) — last, so a
   mid-flight failure never deletes before it creates; removals honor the
   installed-packages guard (#4 semantics).
6. **Write the lock** only after all steps succeed. Failure ⇒ no partial
   lock: the next sync re-derives everything.

`dz status` = steps 1 only, rendered as a diff (up-to-date / rebuild /
newer-tag / missing / orphaned / pinned). `dz update` = sync restricted to
installed packages. **Update-as-diff:** updating is re-resolving the
manifest against the live registry and applying the delta; there is no
separate update algorithm.

## 5. Commands

The user-facing surface (imperative verbs write the same files):

| Command | Behavior |
| --- | --- |
| `dz use <pkg>[@tag]` | mise-style: install-if-missing + write `dz.yaml` (+lock). In a project dir, project manifest; `--global` → user manifest. Idempotent. |
| `dz sync` | reconcile store to `dz.yaml` (blessed order, §4.1) |
| `dz status` | diff report only — no mutation |
| `dz update [<pkg>]` | re-resolve floating tags; apply delta; rewrite lock |
| `dz rollback <pkg>` | flip `current` to a retained prior digest dir |
| `dz install <ref>` | imperative install (writes manifest+lock when in a project context; standalone otherwise) |
| `dz list` | installed packages: name, tag, index digest, source, signed, transport (§7) |
| `dz search [term]` | federated sweep of enabled registries, grouped by source, failures isolated (#48) |
| `dz registry …` | add/list/remove/enable/disable/move/repos (#46/#47) |
| `dz lock` / `dz import` | lock now without install-changes; adopt existing installs into a manifest |

**Ergonomics law (parity invariant):** every command, flag, output field,
and file format behaves identically on Linux and macOS. Divergence is
confined to platform-child resolution, the wrapper template, and loader
detection — never to surface or semantics.

## 6. Architecture

```
reference ──► RESOLVE ──► VERIFY ──► MATERIALIZE ──► store + bin/
              (§4.1)     (§9)      (materializer seam)
```

- **Resolve:** registry manager walks `/v2/` directly
  (go-containerregistry as a library; no docker/crane subprocesses). Catalog
  cache with TTL; tags list; manifest resolution returns index + child
  digests.
- **Verify:** sigstore-go in-process; policy per source; bundle fetch falls
  back index→child digest; attestations surfaced at install.
- **Materialize (the seam):** one interface, one v1 implementation:
  `binary` — unpack full rootfs to `~/.dropzone/packages/<name>/<digest>/`,
  validate the entrypoint (ELF/Mach-O matching host; shell scripts
  rejected), write the POSIX wrapper (bundled-loader invocation on Linux,
  DYLD path on macOS). The seam is reserved for future materializer types
  (e.g. the apple-container transport, §7) — added only when a second real
  type exists, never speculatively.
- **Local store:** `~/.dropzone/{bin,packages/<name>/<digest>/rootfs+metadata.json,cache,config,tmp}`.
  Staging happens under the store (`tmp/install-*`) so the final rename is
  same-filesystem atomic. Retention: current + one prior digest by default
  (rollback window).

## 7. Platforms & execution transport

- **Linux is first-class.** Native install, native execution, the reference
  platform for behavior.
- **darwin parity invariant** (§5): same surface, same files, same output.
  Images shipping `darwin/*` entries install and run natively on macOS — no
  runtime involved. This is how the seed fixture works on the operator's
  Mac.
- **Linux-only images on macOS** are not natively installable — dz reports
  the honest platform error. Two sanctioned transports exist for that gap,
  in strict preference order:
  1. **Ask the publisher for darwin entries** (the default answer; the seed
     does this).
  2. **apple-container transport (opt-in, ACCEPTED 2026-11-29 —** see
     docs/design/apple-container-execution.md**):** Apple's first-party
     `container` runtime (macOS 26+, Apple Silicon) may execute verified
     linux-only images, lane A per-call for stateless CLIs, lane B
     long-lived for servers (EXPOSE-driven 1:1 same-port mapping,
     fail-if-taken, no remapping; foreground dev lifecycle, `--detach`).
     Digest-pinned after dz verifies; darwin-entry images never route
     through it; never a hard dependency.
  3. **Rejected:** docker/podman passthrough (PR #54) — third-party daemon
     dependency, wrapper bloat, different product. The Apple variant is
     distinct enough ONLY because it is first-party, version-gated, and
     spike-measured; if that stops holding, the acceptance expires.

## 8. Registries

- **OCI-only.** No GitHub Releases, no S3, no vendor APIs. GHCR is the
  flagship (anonymous pulls, index-digest signing, referrers support);
  any spec-compliant registry works (Gitea verified live).
- **Order-as-precedence** (podman's steal): registry list order is the
  sweep/display order. `priority` exists as an implementation detail
  (100+insertion-index, stable on removal); the UX is `dz registry move`.
- **enable/disable** is a soft state: disabled = excluded from sweeps
  (search/status/sync), still visible in list, explicitly installable.
- **Federated search:** sweep enabled registries in sweep order, group by
  source, mark installed, isolate per-source failures (#48). One dead
  registry never hides the others.
- **Short names** resolve via `default_registry` (explicit pointer) — never
  list-order first-match. Qualified refs (`registry/name` by config-name,
  `host/name[/path]` by URL) are unambiguous.
- **Catalog discovery is best-effort:** registries may disable `_catalog`
  or auth-gate it; both surface as typed, actionable errors (dz tags hint,
  dz login hint).
- **chainguard seed stays** (documented, chainctl-login path), **dz-smoke
  fixture is the default seed**: this repo's own signed image proves the
  full pipeline with zero third-party dependencies.

## 9. Security model

- **Signature = provenance, not behavior.** Verification answers "who
  signed this digest"; it makes no claim about image content quality.
  Attestations (SBOM, SLSA, vuln-scan) are surfaced, not judged.
- **Policy pinning:** each source may pin an OIDC issuer + identity regex.
  Policy-pinned installs fail hard on verification failure — no override
  flag exists for this case.
- **`--allow-unsigned` / `require_signed: false` are recorded** in metadata
  and the lock (`verified_by` empty ⇒ unsigned install). Audit trail by
  construction.
- **Unpacker is the residual attack surface:** extraction is hardened
  (lexical symlink-map resolution, traversal rejection, no
  publisher-executed code anywhere in the pipeline).
- **Verify-before-pull:** signature verification of manifest+bundle happens
  before any layer bytes are fetched. The provenance chain (verified digest
  ⇒ exact bytes materialized) survives every transport, including the
  apple-container lane (dz verifies the index digest; the runtime pulls
  exactly that digest).

## 10. Roadmap

Milestones (tracking issue #26 holds execution order and PR policy):

- **v0.2.0 — Correctness & Hardening:** ✅ released (digest identity,
  extraction hardening, verify-before-pull, registry noun group, fixture
  CA/platform fixes).
- **v0.3.0 — Declarative Core:** registry UX (#46–#48 ✅), `dz.yaml` +
  `dz.lock.yaml` (#14), reconciler (#15), `dz use`/`sync`/`update`/`status`/
  `rollback`/`import` (#16–#21), DESIGN v2 (this document, #22).
- **v0.4.0 — Parity & Project Scopes:** apple-container backend (#56–#58),
  project-local manifests (#24), parity goldens (#25).

Gates: milestone tags ship only after their named operator-test issues
close.
