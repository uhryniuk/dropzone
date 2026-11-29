# Design: Registry Management & Discovery (v0.3)

Status: ACCEPTED — operator reviewed; decisions recorded in §7 (2026-11-29). Supersedes the registry-management
sections of docs/features/registry_management.md (that doc remains accurate for
what shipped in v0.1/v0.2). Research method: containers-registries.conf spec and
conda configuration docs fetched and quoted directly (2026-11); helm/apt/pip
patterns from their published documentation (fetchers blocked for man7.org and
helm-www raw; behavior cited is stable, documented surface).

## 1. Problem statement

Three triggers, in order of discovery:

1. **Discoverability failure.** `dz add registry` / `dz list registries` shipped
   in v0.1, but the first operator dogfood run produced `dz install <greata-url>`
   without ever finding them. Verb-first discovery (`add registry`) hid the noun
   (`registry`). The fix is a discoverable noun group — but the operator's ask
   went further, toward an apt-shaped model: easy adds, listing with metadata,
   per-registry browsing, a global toggle between sources, and search that
   spans sources.
2. **Search is single-registry.** `dz search` targets exactly one registry
   (default or `--registry`). With multiple sources configured — the normal
   case for a self-hosting team — there is no cross-source view, and no way to
   see what is installed vs available.
3. **No enable/disable.** Removing a registry is guarded (installed packages
   block it), but "keep the source configured, stop consulting it" doesn't
   exist.

## 2. Competitor models — what we steal, what we reject

| Tool | Model | Steal | Reject |
| --- | --- | --- | --- |
| **podman** (`containers-registries.conf`) | `unqualified-search-registries` = ordered array; per-registry `[[registry]]` tables matched by longest-prefix; mirrors | **Order-as-precedence**: the registry list order is the sweep/display order — no numeric priority field. | Longest-prefix table matching (complex; our refs resolve via explicit name or host, which is unambiguous). |
| **helm** (`repo add/list/update` + `search repo`) | Sources are named, centrally listed, and **search output is grouped by repo name** with columns including the repo. `search repo --repo X` scopes to one. | Grouped-by-source search output; one-command add with derived defaults. | The central `index.yaml` (a curated catalog file — that's aqua's model, see below). |
| **apt** (`sources.list`) | Named sources with per-source signing trust (`signed-by=`); `apt policy` shows resolution order and candidates. | **Per-source trust binding**: our `cosign_policy` already binds trust to the source — same idea, keep visible in `registry list`. | Pin-priorities (`apt_preferences`): verbatim-solve complexity we explicitly don't want (no solver). |
| **conda** (`channel_priority`) | `strict` / `flexible` / `disabled`: whether a lower-priority channel may satisfy a request the higher one also has. | The **question** it answers: when two sources offer the same basename, who wins? Our answer below is simpler. | Solver-level priority modes. |
| **pip** (`--index-url` + `--extra-index-url`) | First index that has the artifact wins — criticized precisely because users can't predict which. | The **warning**: implicit multi-source resolution must never be ambiguous. | First-match-wins resolution. |
| **aqua** (registry concept) | "Registries" are *catalog definition files* (tool name → repo mapping), curated in a giant community repo. | Future idea, not now: a curated `dz` catalog repo could make short names cover thousands of tools. Revisit post-v0.3. | Catalog-as-data as the core model — our registries are real OCI sources, not metadata lists. |

**Conclusions:**

- **Steal podman's order-as-precedence and helm's grouped search.** Those two
  cover the operator's asks without importing any solver machinery.
- **Keep explicit `default_registry` for short-name installs.** pip's pain and
  conda's complexity both come from implicit resolution rules. One pointer,
  set by `--default` at add time or `dz registry set-default`, stays
  predictable. Ordered sweep precedence applies only to *discovery*
  operations (search/status), never to installs.
- **Per-source trust stays bound to the source** (cosign policy in the
  registry entry) — apt's `signed-by` was right and we already did it.

## 3. Data model

`config.yaml` registries gain two fields; existing fields unchanged. Existing
configs load unchanged (both fields optional).

```yaml
default_registry: dz-smoke
registries:
  - name: dz-smoke          # required; derived from host if omitted at add time
    url: ghcr.io/uhryniuk
    enabled: true            # new, default true. false = kept in config,
                             # excluded from search sweeps, status, sync;
                             # installs targeting it explicitly still work.
    priority: 0              # new, OPTIONAL. lower = earlier in sweep order.
                             # default: 100 + insertion index (stable, no
                             # renumber churn when entries are removed).
    cosign_policy: {...}     # unchanged
```

Decisions:

- **No numeric `priority` UX surface.** The field exists for explicit control,
  but the documented flow is *list order* (podman-style): `dz registry list`
  shows sweep order; `dz registry move <name> up|down|top` adjusts it. Numbers
  stay an implementation detail unless the operator wants raw control.
- **`default_registry` is untouched.** Short names resolve exactly as today
  (explicit pointer). Rejected alternative: ordered first-match resolution for
  short names (podman's model) — it makes installs depend on list order, which
  reads as ambiguity for the exact case (installs) where we want none.
- **`enabled: false` is a soft state.** Never destructive; `dz registry list`
  shows DISABLED; `dz search`/`dz status` sweeps skip it with a one-line note;
  explicit `dz install greata/tool` against a disabled registry still works
  (it's a hard pin, not a sweep).

## 4. Command surface

New noun group (aliases `reg`); every existing spelling keeps working as an
alias to the same handlers:

```
dz registry add <url> [--name N] [--template T] [--identity-*] [--default]
dz registry list | ls            # name, url, policy, enabled, default marker, sweep order
dz registry remove | rm <name>   # existing installed-packages guard unchanged
dz registry enable <name>        # enabled: true
dz registry disable <name>       # enabled: false
dz registry move <name> up|down|top   # sweep order
dz registry repos <name>         # browse one source: /v2/_catalog listing
dz search [term]                 # FEDERATED: sweep enabled registries
```

- `dz registry add git.greatape.dev` — **one-argument form**, name derived
  from host (`git.greatape.dev`). Two-argument form (`<name> <url>`) stays for
  short aliases (`dz registry add greata git.greatape.dev`). This is the
  apt-easy path: a URL is all you need.
- **`dz search` goes federated.** Sweeps enabled registries in sweep order;
  groups output by source; marks installed packages; per-registry failures are
  isolated in the group header (one unreachable source never hides others —
  same partial-safe rule as `dz update`).

Output shape (federated):

```
git.greatape.dev                      [default: no]
  dilly/crane                         [installed]
  dilly/scraper-mock
  dilly/toolbox
dz-smoke (ghcr.io/uhryniuk)           [default]
  dz-smoke                            [installed]

1 registry skipped (auth required: harbor.example — dz login harbor.example)
```

- Auth-gated catalogs render as a skip line with the `dz login` hint
  (`ErrCatalogAuth`, shipped in the catalog-auth fix), never as a hard error.
- Catalog-less registries (GHCR/Docker Hub class) render as a one-line
  "no catalog" note with the `dz tags` pointer.
- `--registry <name-or-host>` still scopes to exactly one (hostname URLs
  materialize ephemeral registries — shipped).

## 5. Rejected for now (documented so they stay rejected deliberately)

- **Numeric priority pinning** (apt_preferences class) — no solver, no need.
- **Namespace-scoped discovery via vendor APIs** (Gitea `/api/v1/packages`,
  GHCR packages API) — richer than prefix-filtered `_catalog`, but vendor-
  specific; breaks registry-agnosticism. The OCI catalog + prefix filter
  covers the actual need (`dz search dilly/`). Revisit only if a real
  workflow needs cross-vendor per-owner listing.
- **Auto-trust on add.** `dz registry add` without a policy creates a
  no-policy entry — installs still demand `--allow-unsigned`. Adding a
  registry is not trusting it; policies are.
- **Federated installs** ("install from whichever source has it") — pip's
  criticized ambiguity. Installs stay explicit-ref or explicit-default.

## 6. Phased plan

- **Phase A — v0.3 (with the declarative core):** noun group + aliases,
  one-argument add with name derivation, enabled/disable, sweep order
  (`move`), `registry repos`, federated grouped search, config schema +
  migration, tests per surface.
- **Phase B — v0.3 declarative core integration:** registries and package
  sources interplay with `dz.yaml` — manifests reference sources; machine
  trust (policies) stays in `config.yaml`. Design note: the split is
  *shareable intent* (manifest) vs *machine trust* (config).
- **Phase C — private-registry verification:** promote key-based cosign
  verification out of BACKBURNER (policy schema gains `public_key:`; verifier
  skips Fulcio/Rekor). Unlocks cryptographically verified installs from
  git.greatape.dev-class sources where images are signed with a key.
- **Phase D — considered later:** curated catalog repo (aqua-style), vendor
  discovery adapters.

## 7. Decisions (operator, 2026-11-29)

1. **Derived names → resolved.** When `--name` is absent: *prompt for a
   short alias* (interactive sessions); when non-interactive or the answer
   is empty, the **full URL becomes the name verbatim** (`dz registry add
   git.greatape.dev` → name `git.greatape.dev`; a namespaced URL
   `docker.io/chainguard` → name `docker.io/chainguard`). Scripts never
   block on a prompt.
2. **Disabled visibility → shown.** Disabled entries render with a DISABLED
   marker in `registry list`; they stay configured and explicitly
   installable.
3. **Auth-missing sources in sweeps → skip with a note.** One line per
   skipped source with the `dz login <host>` hint; other sources' results
   unaffected.
4. **Default pointer → `--default` flag only.** No `set-default` verb;
   `dz registry add --default` and config edits remain the paths.

## 8. Traceability

Phase A implementation tickets will reference this document's section numbers
in their Verification fields, per the tracking-issue policy (#26). DESIGN.md
v2 (#22) will absorb §3 (data model) and §4 (command surface) once reviewed.
