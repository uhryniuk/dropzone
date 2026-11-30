// Package reconcile is the single mutation path between desired state
// (dz.yaml) and reality (lock + disk). #15; DESIGN.md §4.1 normative.
//
// Plan computes per-package actions from (manifest entry, lock entry,
// disk state). Apply executes them in the blessed order — installs,
// then updates, then repairs, removals LAST — and writes the lock only
// after everything succeeds (failure ⇒ no partial lock; the next run
// re-plans).
//
// Guardrail (#26 rule-of-two): the materializer stays a function inside
// packagehandler; the seams here are narrow consumer-defined interfaces
// (Views/Resolver/Mutator) so the engine is hermetically testable — the
// seam is the function boundary, nothing more.
package reconcile

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/uhryniuk/dropzone/internal/manifest"
)

// Kind is what Plan decided for a package.
type Kind string

const (
	NoOp    Kind = "no-op"
	Install Kind = "install"
	Update  Kind = "update"
	Remove  Kind = "remove"
	Repair  Kind = "repair"
)

// Action is one planned mutation.
type Action struct {
	Kind   Kind
	Name   string
	Spec   manifest.PackageSpec // desired spec (zero for Remove)
	Target string               // resolved target index digest (Install/Update)
	Reason string               // human-readable why
}

// Plan is the full mutation set for one reconcile pass.
type Plan struct {
	Actions []Action // ordered: install → update → repair → remove
	Skipped map[string]string
}

// HasWork reports whether any action would mutate state.
func (p *Plan) HasWork() bool {
	for _, a := range p.Actions {
		if a.Kind != NoOp {
			return true
		}
	}
	return false
}

// State is the per-package disk snapshot the planner needs.
type State struct {
	Exists         bool
	IndexDigest    string // from current metadata ("" if none)
	ChildDigest    string
	Platform       string
	Signer         string
	WrapperHealthy bool // wrapper script present and ours
	CurrentHealthy bool // current symlink present and resolvable
}

// Views inspects disk state (no mutation).
type Views interface {
	PackageState(name string) (State, error)
	KnownNames() ([]string, error)
}

// Resolver maps a manifest spec to its target index digest. Floating
// tags hit the network; digest pins are resolved by the planner itself
// (spec.Digest) without any Resolver involvement.
type Resolver interface {
	IndexDigest(ctx context.Context, spec manifest.PackageSpec, name string) (string, error)
}

// Mutator executes one action through the blessed-order pipeline.
// Install must route through the existing verify→pull→materialize→
// metadata→SetCurrent→wrapper path and return the lock entry the
// install produced.
type Mutator interface {
	Install(ctx context.Context, name string, spec manifest.PackageSpec) (manifest.LockEntry, error)
	Repair(name string) error
	Remove(name string) error
}

// PlanOptions controls plan scope.
type PlanOptions struct {
	// AllowRemoves plans removal of lock/disk entries absent from the
	// manifest. sync: true. status: true (plan-only view). update:
	// false (updates never remove).
	AllowRemoves bool
	// LocalOnly treats a lock-verified, healthy, digest-matching entry
	// as up-to-date WITHOUT resolving floating tags (offline status).
	// sync must leave this false — its job is upstream drift detection.
	LocalOnly bool
}

// Reconciler compares desired vs resolved vs disk and applies the delta.
type Reconciler struct {
	Manifest *manifest.Manifest
	Lock     *manifest.Lock // mutated by Apply; persisted via SaveLock
	Views    Views
	Resolver Resolver // required when any entry floats (tag without digest)
	Mutator  Mutator
	// SaveLock persists the lock after a successful Apply. Called only
	// when the apply completed without error (no partial locks).
	SaveLock func(*manifest.Lock) error
}

// Plan builds the mutation set. Resolution of floating tags happens here
// (that's where drift is detected); resolver failures land in
// Plan.Skipped so one unreachable source never blocks the others
// (partial-safe, same rule as federated search).
func (r *Reconciler) Plan(ctx context.Context, opts PlanOptions) (*Plan, error) {
	plan := &Plan{Skipped: map[string]string{}}

	names := make([]string, 0, len(r.Manifest.Packages))
	for n := range r.Manifest.Packages {
		names = append(names, n)
	}
	sort.Strings(names)

	for _, name := range names {
		spec := r.Manifest.Packages[name]
		st, err := r.Views.PackageState(name)
		if err != nil {
			plan.Skipped[name] = fmt.Sprintf("disk state unreadable: %v", err)
			continue
		}

		// Target digest: hard pins need no network. Floating tags hit
		// the resolver (that IS sync's drift check) — UNLESS LocalOnly
		// (status default): the lock records the last resolution, so
		// lock==disk means locally satisfied and status stays offline-
		// fast (#21 acceptance: import → status clean without network).
		var target string
		if spec.Digest != "" {
			target = spec.Digest
		} else if opts.LocalOnly {
			if le, locked := r.Lock.Entries[name]; locked && le.IndexDigest != "" &&
				st.IndexDigest == le.IndexDigest && st.WrapperHealthy && st.CurrentHealthy {
				plan.Actions = append(plan.Actions, Action{Kind: NoOp, Name: name, Spec: spec,
					Target: le.IndexDigest, Reason: "up to date (lock matches disk)"})
				continue
			}
			if r.Resolver == nil {
				plan.Skipped[name] = "floating tag — no lock resolution and no resolver (run: dz status --check-registry)"
				continue
			}
			t, err := r.Resolver.IndexDigest(ctx, spec, name)
			if err != nil {
				plan.Skipped[name] = err.Error()
				continue
			}
			target = t
		} else {
			if r.Resolver == nil {
				plan.Skipped[name] = "floating tag but no resolver configured"
				continue
			}
			target, err = r.Resolver.IndexDigest(ctx, spec, name)
			if err != nil {
				plan.Skipped[name] = err.Error()
				continue
			}
		}

		switch {
		case !st.Exists:
			// No disk state — full install. A stale lock entry without
			// disk (partial state from a crash) is still an install;
			// the pipeline overwrites cleanly.
			plan.Actions = append(plan.Actions, Action{Kind: Install, Name: name, Spec: spec,
				Target: target, Reason: "not installed"})
		case st.IndexDigest != target:
			plan.Actions = append(plan.Actions, Action{Kind: Update, Name: name, Spec: spec,
				Target: target,
				Reason: fmt.Sprintf("digest drift: %s → %s", short(st.IndexDigest), short(target))})
		case !st.WrapperHealthy || !st.CurrentHealthy:
			plan.Actions = append(plan.Actions, Action{Kind: Repair, Name: name, Spec: spec,
				Target: target,
				Reason: repairReason(st)})
		default:
			le, locked := r.Lock.Entries[name]
			switch {
			case !locked:
				// Disk matches the manifest but the lock never recorded
				// it (pre-declarative install, or hand-deleted lock):
				// adopt — lock-only write, no disk mutation.
				plan.Actions = append(plan.Actions, Action{Kind: Repair, Name: name, Spec: spec,
					Target: target,
					Reason: "adopting installed package into lock"})
			case le.IndexDigest != target:
				// Lock disagrees with disk despite a healthy install
				// (hand-edited lock, partial historical write): re-record.
				plan.Actions = append(plan.Actions, Action{Kind: Repair, Name: name, Spec: spec,
					Target: target,
					Reason: "lock out of sync with disk — re-recording"})
			default:
				plan.Actions = append(plan.Actions, Action{Kind: NoOp, Name: name, Spec: spec,
					Target: target, Reason: "up to date"})
			}
		}
	}

	// Orphans: on disk or in the lock but not in the manifest.
	if opts.AllowRemoves {
		known, err := r.Views.KnownNames()
		if err != nil {
			return nil, err
		}
		inManifest := map[string]bool{}
		for n := range r.Manifest.Packages {
			inManifest[n] = true
		}
		orphans := map[string]bool{}
		for _, n := range known {
			if !inManifest[n] {
				orphans[n] = true
			}
		}
		for n := range r.Lock.Entries {
			if !inManifest[n] {
				orphans[n] = true
			}
		}
		for n := range orphans {
			plan.Actions = append(plan.Actions, Action{Kind: Remove, Name: n,
				Reason: "not in manifest"})
		}
	}

	return plan, nil
}

// Apply executes the plan: installs, then updates, then repairs,
// removals LAST (a mid-flight failure must never delete before it
// creates — DESIGN.md §4.1). The lock is saved once, at the end, only
// on full success.
func (r *Reconciler) Apply(ctx context.Context, plan *Plan) error {
	byKind := map[Kind][]Action{}
	for _, a := range plan.Actions {
		if a.Kind != NoOp {
			byKind[a.Kind] = append(byKind[a.Kind], a)
		}
	}

	lockChanged := false
	run := func(actions []Action, fn func(a Action) error) error {
		for _, a := range actions {
			if err := fn(a); err != nil {
				return fmt.Errorf("%s (%s): %w", a.Name, a.Kind, err)
			}
		}
		return nil
	}

	if err := run(byKind[Install], func(a Action) error {
		entry, err := r.Mutator.Install(ctx, a.Name, a.Spec)
		if err != nil {
			return err
		}
		if r.Lock.Entries == nil {
			r.Lock.Entries = map[string]manifest.LockEntry{}
		}
		r.Lock.Entries[a.Name] = entry
		lockChanged = true
		return nil
	}); err != nil {
		return err
	}

	if err := run(byKind[Update], func(a Action) error {
		entry, err := r.Mutator.Install(ctx, a.Name, a.Spec)
		if err != nil {
			return err
		}
		r.Lock.Entries[a.Name] = entry
		lockChanged = true
		return nil
	}); err != nil {
		return err
	}

	if err := run(byKind[Repair], func(a Action) error {
		// Repair re-materializes wrapper/current when unhealthy; for
		// lock-only adoption the write below is the whole job.
		if err := r.Mutator.Repair(a.Name); err != nil {
			return err
		}
		// Re-record when missing OR stale (digest ≠ what we just
		// verified on disk) — the lock must end up describing reality.
		existing, locked := r.Lock.Entries[a.Name]
		if !locked || existing.IndexDigest != a.Target {
			st, err := r.Views.PackageState(a.Name)
			if err != nil {
				return err
			}
			r.Lock.Entries[a.Name] = manifest.LockEntry{
				IndexDigest: st.IndexDigest,
				ChildDigest: st.ChildDigest,
				Platform:    st.Platform,
				VerifiedBy:  st.Signer,
				InstalledAt: time.Now().UTC(),
			}
			lockChanged = true
		}
		return nil
	}); err != nil {
		return err
	}

	// Removals last: creates before deletes, always.
	if err := run(byKind[Remove], func(a Action) error {
		if err := r.Mutator.Remove(a.Name); err != nil {
			return err
		}
		delete(r.Lock.Entries, a.Name)
		lockChanged = true
		return nil
	}); err != nil {
		return err
	}

	if lockChanged && r.SaveLock != nil {
		return r.SaveLock(r.Lock)
	}
	return nil
}

func repairReason(st State) string {
	switch {
	case !st.WrapperHealthy && !st.CurrentHealthy:
		return "wrapper and current symlink unhealthy"
	case !st.WrapperHealthy:
		return "wrapper missing or not a dropzone wrapper"
	default:
		return "current symlink unhealthy"
	}
}

func short(d string) string {
	if len(d) > 19 {
		return d[:19] + "…"
	}
	return d
}
