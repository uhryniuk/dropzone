# Design: Apple `container` runtime as an optional macOS execution backend

Status: ACCEPTED — all §7 decisions recorded (operator, 2026-11-29). Spike-grounded (hands-on Nov 29, see §2). Supersedes the
rejected docker-passthrough design (PR #54, rejected unmerged) for macOS;
NOT a revival of it — the differentiator is first-party-ness, and the
boundaries are now measured instead of imagined.

## 1. The capability

Apple's Containerization framework + `container` CLI (macOS 26+, Apple
Silicon) runs Linux OCI images in lightweight per-container VMs:
sub-second boot, direct OCI-registry pulls, launchd-managed API service,
bind mounts with host-ownership mapping. Verified live (§2).

## 2. Spike results (operator machine: macOS 26.2, arm64)

| Probe | Result |
| --- | --- |
| Install (brew) + `container system start` | ✓ API service up; one-time kernel fetch (`--recommended` → Kata 4.3.1) |
| Warm `container run --rm alpine true` | ~1.3s wall (progress display + VM boot; no Docker Desktop involved) |
| Private pull, no auth | ✗ refused: Gitea's `/v2/token` challenge is non-standard ("insecure credential exchange") |
| `container registry login git.greatape.dev` + pull | ✓ **`dilly/hello-dz` ran: "hello from dz test image v1.0.0"** |
| Bind mount + ownership | ✓ host file visible; VM-created file lands as `dylan:wheel` on host (mapped) |
| Process identity | root inside the VM (expected — it's a VM) |

## 3. What this is and is not

**Is:** an optional macOS-native execution backend for **linux-only images**
on Apple Silicon — the category that is otherwise uninstallable (the entire
public ecosystem). First-party: no Docker Desktop, no licensing, no daemon
lifecycle; the runtime is launchd-managed by macOS.

**Is not:** a replacement for native installs. Images with a `darwin/*` entry
(the seed, org registries that build darwin variants) install and run
natively with no VM — that remains the pure experience. And the execution
boundary is *moved*, not removed: tools run inside a Linux VM with cwd/home
as the mounted interface.

## 3.1 Two architectures

**A. Per-call run — stateless CLI tools (v1).** Wrapper execs
`container run --rm … <image>@<pinned-digest> <args>` per invocation.
Stateless, digest-pinned, drift/rollback/retention unchanged. Cost:
~1.3s per call (spike-measured).

**B. Long-lived container — servers/stateful tools.** Ephemeral
per-call containers die with the main process, so backgrounded daemons
(nginx, redis) need a persistent per-tool container: created at install
with ports published explicitly, managed via `dz start/stop`, exec per
invocation (~50-100ms). Phase 2 for speed; **required for servers**.

## 3.1 The two canonical use cases (operator-clarified)

**1. `ruby main.rb` — script interpreter over host files (lane A).**
The wrapper bind-mounts cwd and $HOME at identical paths and execs the
verified interpreter: `container run --rm --user $(id -u):$(id -g)
-v "$PWD:$PWD" -w "$PWD" -v "$HOME:$HOME" ruby@<pinned> main.rb`.
Works from any directory; piping and Ctrl+C propagate; files the
script writes land on the host with mapped ownership (spike-verified).
Caveats: cross-mount I/O is slower than native; the script runs as
VM-root (uid-mapped via --user; uid-sensitive tools like npm behave
differently); paths outside the mounts don't exist in the VM.

**2. `nginx` — servers (lane B).** Persistent per-tool container, and the
port model is deliberately rigid (operator decision, §7.5): **ports map
1:1 to the Mac host — same number, or fail.** Port sources come from the
image's EXPOSE declarations; if the host port is occupied the install
fails telling you exactly what to stop. No remapping, no fallbacks, no
ranges — the goal is that people forget a container runner exists, and
nothing says "there is a runner" like a surprise `8081`.

Lifecycle mirrors a native dev process: `nginx` runs **foreground**
(Ctrl+C stops it — the `npm run dev` model), `--detach` backgrounds it,
and `dz stop nginx` stops a detached one. Image has no EXPOSE and needs
ports? It can't be a passthrough server — documented constraint, not a
config flag.

## 4. Design shape (v1)

- **Trigger:** `dz install` of a linux-only image on darwin/arm64 when the
  `container` runtime is detected → offer passthrough (per-install confirm,
  remembered per registry; `ask|always|never` config). Not detected → today's
  honest platform error.
- **Wrapper:** `#!/bin/sh\nexec container run --rm <url>@<pinned-digest> "$@"`
  — digest-pinned, so drift/rollback/retention semantics unchanged.
- **Verification order:** dz resolves and VERIFIES the tag's digest first
  (manifest + bundle — no full pull needed), THEN the wrapper pins that
  digest for the runtime to pull. The provenance chain (dz-verified digest ⇒
  exact bytes executed) survives the boundary. Gitea auth inside the runtime
  handled by a one-time `container registry login` seeded from dz's stored
  credentials **with explicit consent** (secrets never copied silently).
- **Darwin-entry images:** never routed through the runtime — native wins.
- **Parity:** `dz list` gains TRANSPORT (`native` / `apple-container`);
  Linux behavior unchanged (native always). macOS < 26 / Intel: feature
  absent, honest error unchanged.

## 5. Rejected-with-reason (carried from PR #54)

Docker/podman passthrough: rejected (breaks native promise, wrapper bloat,
different product). The Apple variant is different enough to propose only
because: first-party runtime, macOS-version-gated, no daemon licensing, and
the spike measured the boundary instead of imagining it. If any of that
stops being true, this design expires too.

## 6. Known costs (spike-measured)

- ~1.3s per cold-ish invocation (Docker-Desktop-class; not OrbStack-fast).
  Hot-loop tools will feel it.
- macOS 26+ / Apple Silicon only — feature-detected, others unaffected.
- Apple's runtime is 0.x-evolving (API surfaces may move); dz treats it as
  best-effort transport, never a hard dependency.
- Root inside the VM: the tool runs as VM-root with mounted-host access.
  Same writability blast radius as native (HOME), different isolation shape.

## 7. Decisions (operator, 2026-11-29 — all answered)

1. **v1 shape → ACCEPTED**, as a v0.4 feature after the declarative core.
2. **Per-install confirm, remembered per registry** (`ask|always|never`,
   default `ask`) → ACCEPTED.
3. **Seed `container registry login` from dz's stored credentials with an
   explicit consent prompt** → ACCEPTED (secrets never copied silently).
4. **Default first-run never touches the runtime** → ACCEPTED (darwin-entry
   images like the seed install natively; passthrough is opt-in for
   linux-only).
5. **Servers in scope** → ACCEPTED, with a deliberately rigid port model:
   **EXPOSE-driven, 1:1 same-port mapping to the Mac host, fail-if-taken,
   no remapping/fallbacks/ranges** ("we just want people to forget there
   is a container runner"). Foreground default (Ctrl+C lifecycle,
   dev-server model), `--detach` for background, `dz stop <name>` for
   detached. Images without EXPOSE cannot be passthrough servers —
   documented constraint, not a config flag.

## 8. Traceability

Implements the darwin-reality direction (README Platforms section); tickets
will reference §4/§7. Companion: #53 (platform-aware markers — passthrough
packages mark `linux via apple-container`).
