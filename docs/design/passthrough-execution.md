# Design: Linux Passthrough Execution (macOS & incompatible-host strategy)

Status: PROPOSED — awaiting operator review on the §7 decisions. Extends the
platform story: today a linux-only image on darwin (the whole public ecosystem)
fails with an honest platform error. This design makes those images *usable*
by delegating execution to an existing Linux runtime, without violating the
no-emulation non-goal — it is delegation, not translation.

## 1. Problem statement

Containers are a Linux runtime artifact: there is no darwin container runtime,
so the public ecosystem publishes `linux/*` exclusively. Consequence today:
dropzone on macOS can only install images that ship `darwin/*` entries —
effectively only our own fixture. Meanwhile every user's Mac has a Linux
kernel one `docker run` away (Docker Desktop, OrbStack, colima, podman
machine).

The operator's framing: "a single container that we call all of these binaries
through."

## 2. Prior art — what exists and what it teaches

| Tool | Mechanism | Lesson |
| --- | --- | --- |
| **distrobox** (Linux) | One long-lived container; host `$HOME` mounted; `distrobox-export` writes host wrappers that `exec` into the container | The exact "single container, call everything through it" pattern; wrappers are tiny and per-tool; user-namespace mapping keeps file ownership sane |
| **OrbStack** (macOS) | Lightweight Linux VM + "machines"; near-zero-start containers; docker-compatible socket | The perf bar: a passthrough wrapper is acceptable only if per-call overhead stays low; OrbStack proves it can be ~50ms |
| **docker compose run / docker run** | Per-call ephemeral containers | Stateless robustness; cold ~100-800ms (Desktop), warm ~100-200ms |
| **Lima / colima** | VM-first, CLI wrappers via `limactl shell` | Works, but VM-lifecycle management is its own product; dz should be a *client* of existing runtimes, never manage a VM |
| **Rosetta-for-Linux** (Docker Desktop) | x86→ARM translation *inside* the Linux VM | Solves arch mismatch only; the OS mismatch still needs the VM. Confirms: no VM, no linux binaries on darwin |
| **qemu-user on non-Linux hosts** | Syscall forwarding | Requires host kernel ≡ guest syscall ABI — dead end for darwin. Non-goal stays |

**Conclusions:** delegate to an existing runtime via its standard interface
(docker-compatible socket). Two viable architectures below. Never build or
manage a VM.

## 3. Two architectures

### A. Per-call run (recommended for v1)

Wrapper execs `docker run --rm … <image>@<digest> <args>` per invocation.

- Stateless: no lifecycle, no daemon, survives reboots trivially.
- The image lives in the runtime's own store (`docker pull image@digest`).
- **Provenance chain preserved through the boundary**: dz pulls + verifies
  (existing path), then loads the *verified* image into the runtime
  (go-containerregistry tarball → `docker load`). dz is the only
  run-a-docker-wrapper tool that verifies before the runtime ever sees it.
- Digest-pinned wrappers: `image@sha256:…` — drift detection, rollback and
  retention keep working unchanged (re-pin wrapper on update; `docker rmi`
  old digests on prune).
- Cost: per-call overhead (~100-800ms Desktop, less on OrbStack).

### B. Long-lived shared container (distrobox model; phase 2)

One small distro container (alpine/debian) kept running; images unpacked into
a shared volume; wrappers `docker exec` into it and invoke the same
`--library-path` shim script *inside* the container.

- Per-call cost ~30-80ms (exec into a warm container).
- Reuses the entire existing shim/wrapper generator — relocated into the
  container rather than rewritten.
- Costs: lifecycle (auto-start on first call, idle stop), volume management,
  upgrade-in-place, more state to reconcile (`dz doctor` grows a runtime
  section).

Recommendation: **A first, B as a phase-2 speed mode.** A's simplicity buys
correctness; B exists if hot-path tools hurt.

## 4. Execution environment

- **User mapping:** `--user $(id -u):$(id -g)` — files created in mounts are
  owned by the invoking user, not root (distrobox lesson).
- **Default mounts:** cwd (bind, same path + `-w "$PWD"`), `$HOME` (rw —
  same blast radius as a native install), `/tmp`, TZ. Interactive TTY
  detection adds `-t`; `-i` always.
- **Network:** default bridge (outbound works). Port publishing is opt-in
  config, not default (CLI tools rarely listen; servers should be real
  containers, not dz packages).
- **What this does to the security model:** isolation *improves* in one axis
  (the tool runs in a separate mount/PID namespace; it cannot touch the host
  outside mounts) and stays equal in the others (mounted HOME is fully
  writable; network is full). Verification semantics unchanged: verify →
  load → run, with the digest recorded in metadata as today.
- **Parity invariant:** commands and flags identical everywhere; the
  *transport* differs and is visible — `dz list` gains a TRANSPORT column
  (`native` / `passthrough`). Linux hosts keep native installs (strictly
  better there). Bonus use case on Linux: passthrough solves ABI mismatch
  (musl binary on glibc host) without containers-of-containers.

## 5. Runtime detection

`docker` (Desktop/colima) → `podman` → error with per-runtime guidance.
Docker-compatible sockets cover OrbStack automatically. Podman differences
(rootless defaults, no Desktop helper) evaluated in Phase P1.

## 6. User experience

```
$ dz install ghcr.io/chainguard/nginx          # on macOS
! image is linux-only (linux/amd64, linux/arm64); no darwin entry.
? Docker detected — install with linux passthrough? [Y/n]
Installed nginx latest (sha256:ab12…) via passthrough
  Binary:   ~/.dropzone/bin/nginx    (runs inside the dz-passthrough runtime)
  Signed by: https://github.com/chainguard-images/…
```

- Opt-in per install (confirm), then remembered per registry (`passthrough:
  ask|always|never` in config; default `ask`).
- `dz list` marks transport; `dz status`/doctor check runtime health for
  passthrough packages.
- Offline/unreachable runtime → wrapper errors clearly ("dz passthrough
  runtime not running — start Docker Desktop or run: colima start").

## 7. Decisions requested from the operator

1. **Runtime targets for v1:** docker-compatible only (Desktop/OrbStack/
   colima), or docker + podman both?
2. **Confirmation UX:** per-install confirm then remember (proposed), or a
   config flip before first use?
3. **Default mounts:** cwd + HOME + /tmp + TZ (proposed) — anything else
   mandatory (SSH agent, gpg-agent)?
4. **Architecture order:** per-call (A) first, long-lived (B) as phase 2 —
   agree?
5. **Linux passthrough:** support as an opt-in ABI-mismatch escape hatch on
   Linux too, or darwin-only in v1?

## 8. Phasing

- **P1 (post-v0.3 declarative core):** runtime detection, `--passthrough`
  install path, wrapper template family v2, load-verified-image boundary,
  TRANSPORT column, doctor runtime checks.
- **P2:** long-lived shared-container speed mode; retention integration
  (`docker rmi` on prune).
- **P3:** podman polish; per-package mount config; `dz registry` interplay
  (a registry can be marked passthrough-preferred).

## 9. What this does NOT change

- Signature verification is and stays the gate (§security model).
- No VM management, ever — dz is a client of runtimes the user already runs.
- Native installs remain first-class and preferred where possible; passthrough
  is for linux-only images on incompatible hosts (and ABI mismatch).
- The no-solver / no-package-scripts pillars are untouched (wrappers still
  contain no publisher logic; the container is just where exec happens).
