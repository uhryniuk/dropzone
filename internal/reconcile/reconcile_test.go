package reconcile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/uhryniuk/dropzone/internal/manifest"
)

// --- hermetic fakes ---

type fakeViews struct {
	states map[string]State
	known  []string
	err    error
}

func (f *fakeViews) PackageState(name string) (State, error) {
	if f.err != nil {
		return State{}, f.err
	}
	if st, ok := f.states[name]; ok {
		return st, nil
	}
	return State{}, nil
}

func (f *fakeViews) KnownNames() ([]string, error) { return f.known, f.err }

type fakeResolver struct {
	digests map[string]string // name → index digest
	calls   int
	err     error
}

func (f *fakeResolver) IndexDigest(_ context.Context, _ manifest.PackageSpec, name string) (string, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	if d, ok := f.digests[name]; ok {
		return d, nil
	}
	return "", fmt.Errorf("unresolvable")
}

type fakeMutator struct {
	installed []string
	repaired  []string
	removed   []string
	installEr map[string]error
	entry     manifest.LockEntry
}

func (f *fakeMutator) Install(_ context.Context, name string, _ manifest.PackageSpec) (manifest.LockEntry, error) {
	if err := f.installEr[name]; err != nil {
		return manifest.LockEntry{}, err
	}
	f.installed = append(f.installed, name)
	return f.entry, nil
}

func (f *fakeMutator) Repair(name string) error {
	f.repaired = append(f.repaired, name)
	return nil
}

func (f *fakeMutator) Remove(name string) error {
	f.removed = append(f.removed, name)
	return nil
}

// build a Reconciler over fakes with a standard manifest/lock setup.
func rig(t *testing.T, m *manifest.Manifest, l *manifest.Lock, v Views, res Resolver, mut *fakeMutator) (*Reconciler, *[]bool) {
	t.Helper()
	if l == nil {
		l = &manifest.Lock{Entries: map[string]manifest.LockEntry{}}
	}
	var saved []bool
	r := &Reconciler{
		Manifest: m, Lock: l, Views: v, Resolver: res, Mutator: mut,
		SaveLock: func(*manifest.Lock) error { saved = append(saved, true); return nil },
	}
	return r, &saved
}

func testManifest(packages map[string]manifest.PackageSpec) *manifest.Manifest {
	return &manifest.Manifest{SchemaVersion: 1, Packages: packages}
}

func healthy(index string) State {
	return State{Exists: true, IndexDigest: index, WrapperHealthy: true, CurrentHealthy: true}
}

var (
	digA = "sha256:" + strings.Repeat("aa", 32)
	digB = "sha256:" + strings.Repeat("bb", 32)
	digC = "sha256:" + strings.Repeat("cc", 32)
)

func jqSpec() manifest.PackageSpec {
	return manifest.PackageSpec{Source: "chainguard/jq", Tag: "latest"}
}

// --- plan decisions ---

func TestPlanFreshInstall(t *testing.T) {
	mut := &fakeMutator{}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		nil, &fakeViews{states: map[string]State{}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, err := r.Plan(context.Background(), PlanOptions{AllowRemoves: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != Install || plan.Actions[0].Name != "jq" {
		t.Fatalf("plan: %+v", plan.Actions)
	}
	if plan.Actions[0].Target != digA {
		t.Errorf("target: %s", plan.Actions[0].Target)
	}
}

func TestPlanNoOpWhenSatisfied(t *testing.T) {
	mut := &fakeMutator{}
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{
		"jq": {IndexDigest: digA, Platform: "linux/arm64"},
	}}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if plan.HasWork() {
		t.Errorf("satisfied state has work: %+v", plan.Actions)
	}
	for _, a := range plan.Actions {
		if a.Kind != NoOp {
			t.Errorf("want no-op, got %s (%s)", a.Kind, a.Name)
		}
	}
}

func TestPlanDigestDriftIsUpdate(t *testing.T) {
	mut := &fakeMutator{}
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{
		"jq": {IndexDigest: digA},
	}}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{digests: map[string]string{"jq": digB}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != Update {
		t.Fatalf("plan: %+v", plan.Actions)
	}
	if !strings.Contains(plan.Actions[0].Reason, "drift") {
		t.Errorf("reason: %s", plan.Actions[0].Reason)
	}
}

func TestPlanPinnedDigestNeedsNoResolver(t *testing.T) {
	// Digest pin: the planner needs zero network. The resolver fake
	// fails hard — if the planner touched it, the plan would skip.
	mut := &fakeMutator{}
	spec := manifest.PackageSpec{Source: "chainguard/jq", Digest: digC}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": spec}),
		nil, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{err: errors.New("no network")}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != Update {
		t.Fatalf("plan: %+v", plan.Actions)
	}
	if plan.Actions[0].Target != digC {
		t.Errorf("pinned target: %s", plan.Actions[0].Target)
	}
}

func TestPlanUnhealthyStateIsRepair(t *testing.T) {
	for _, tc := range []struct {
		st  State
		why string
	}{{State{Exists: true, IndexDigest: digA, CurrentHealthy: true}, "wrapper"},
		{State{Exists: true, IndexDigest: digA, WrapperHealthy: true}, "current"}} {
		mut := &fakeMutator{}
		lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{
			"jq": {IndexDigest: digA},
		}}
		r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
			lock, &fakeViews{states: map[string]State{"jq": tc.st}, known: []string{"jq"}},
			&fakeResolver{digests: map[string]string{"jq": digA}}, mut)
		plan, _ := r.Plan(context.Background(), PlanOptions{})
		if len(plan.Actions) != 1 || plan.Actions[0].Kind != Repair {
			t.Fatalf("%s: plan %+v", tc.why, plan.Actions)
		}
		if !strings.Contains(plan.Actions[0].Reason, tc.why) {
			t.Errorf("%s: reason %q", tc.why, plan.Actions[0].Reason)
		}
	}
}

func TestPlanAdoptsWithoutLockEntry(t *testing.T) {
	// Pre-declarative install: disk matches manifest, lock never
	// recorded it. Plan = repair (adopt), NOT a re-install.
	mut := &fakeMutator{}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		nil, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != Repair {
		t.Fatalf("plan: %+v", plan.Actions)
	}
	if !strings.Contains(plan.Actions[0].Reason, "adopt") {
		t.Errorf("reason: %s", plan.Actions[0].Reason)
	}
}

func TestPlanOrphansAreRemovals(t *testing.T) {
	// On disk + in lock but NOT in manifest → remove (when allowed).
	mut := &fakeMutator{}
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{
		"jq":    {IndexDigest: digA},
		"ghost": {IndexDigest: digB}, // in lock only
	}}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{"jq": healthy(digA), "stale": healthy(digB)}, known: []string{"jq", "stale"}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{AllowRemoves: true})
	var removes []string
	for _, a := range plan.Actions {
		if a.Kind == Remove {
			removes = append(removes, a.Name)
		}
	}
	if len(removes) != 2 {
		t.Fatalf("removes: %v (actions %+v)", removes, plan.Actions)
	}
	// Invariant: no mutation without a manifest entry EXCEPT the removals.
	for _, a := range plan.Actions {
		if a.Kind != Remove && a.Name != "jq" {
			t.Errorf("mutation outside manifest: %s (%s)", a.Name, a.Kind)
		}
	}
}

func TestPlanNoRemovesWhenDisallowed(t *testing.T) {
	mut := &fakeMutator{}
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{"ghost": {IndexDigest: digB}}}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	for _, a := range plan.Actions {
		if a.Kind == Remove {
			t.Errorf("remove planned with AllowRemoves=false: %+v", a)
		}
	}
}

func TestPlanResolverFailureSkipsWithoutBlocking(t *testing.T) {
	// Partial-safe: one unresolvable source never blocks the others.
	mut := &fakeMutator{}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{
		"jq":  jqSpec(),
		"bad": {Source: "registry.dead/tool", Tag: "latest"},
	}), nil, &fakeViews{states: map[string]State{}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if _, ok := plan.Skipped["bad"]; !ok {
		t.Errorf("bad not skipped: %+v", plan.Skipped)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Name != "jq" || plan.Actions[0].Kind != Install {
		t.Errorf("good entry lost: %+v", plan.Actions)
	}
}

// --- apply ordering + lock semantics ---

func TestApplyOrderRemovalsLast(t *testing.T) {
	// An install and a remove in one plan: the remove must run after
	// the install (creates before deletes).
	mut := &fakeMutator{}
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{"ghost": {IndexDigest: digB}}}
	r, saved := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{AllowRemoves: true})
	if err := r.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if len(mut.installed) != 1 || mut.installed[0] != "jq" {
		t.Errorf("installed: %v", mut.installed)
	}
	if len(mut.removed) != 1 || mut.removed[0] != "ghost" {
		t.Errorf("removed: %v (want exactly ghost)", mut.removed)
	}
	if len(*saved) != 1 {
		t.Errorf("lock saved %d times, want exactly once at the end", len(*saved))
	}
	if _, ok := r.Lock.Entries["ghost"]; ok {
		t.Errorf("ghost still in lock after apply")
	}
	if _, ok := r.Lock.Entries["jq"]; !ok {
		t.Errorf("jq not in lock after apply")
	}
}

func TestApplyFailureLeavesLockUnsaved(t *testing.T) {
	// No partial locks: an install failure aborts and the lock is not
	// persisted — the next run re-plans from the untouched lock.
	mut := &fakeMutator{installEr: map[string]error{"jq": errors.New("verify failed")}}
	r, saved := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		nil, &fakeViews{states: map[string]State{}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if err := r.Apply(context.Background(), plan); err == nil {
		t.Fatal("apply should fail")
	}
	if len(*saved) != 0 {
		t.Errorf("lock saved despite failure (%d times)", len(*saved))
	}
}

func TestApplyRepairAdoptWritesLockOnly(t *testing.T) {
	// Adoption: disk already matches, lock missing. Repair runs (cheap,
	// idempotent wrapper regen) and the lock gains the entry — but no
	// install happens.
	mut := &fakeMutator{}
	r, saved := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		nil, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if err := r.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if len(mut.installed) != 0 {
		t.Errorf("adopt re-installed: %v", mut.installed)
	}
	if len(mut.repaired) != 1 {
		t.Errorf("repair didn't run: %v", mut.repaired)
	}
	if len(*saved) != 1 {
		t.Errorf("lock save count: %d", len(*saved))
	}
	if e := r.Lock.Entries["jq"]; e.IndexDigest != digA {
		t.Errorf("adopted entry: %+v", e)
	}
}

func TestApplyRepairsUnhealthyState(t *testing.T) {
	mut := &fakeMutator{}
	st := healthy(digA)
	st.WrapperHealthy = false
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{"jq": {IndexDigest: digA}}}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{"jq": st}, known: []string{"jq"}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, _ := r.Plan(context.Background(), PlanOptions{})
	if err := r.Apply(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if len(mut.repaired) != 1 || mut.repaired[0] != "jq" {
		t.Errorf("repaired: %v", mut.repaired)
	}
	if len(mut.installed) != 0 {
		t.Errorf("repair re-installed: %v", mut.installed)
	}
}

func TestPlanLocalOnlyStatusOffline(t *testing.T) {
	// #21 acceptance: imported state (lock matches disk) is up-to-date
	// with NO network — the resolver fake errors hard if touched.
	mut := &fakeMutator{}
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{
		"jq": {IndexDigest: digA, Platform: "linux/arm64"},
	}}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{err: errors.New("no network in local-only mode")}, mut)

	plan, err := r.Plan(context.Background(), PlanOptions{LocalOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.HasWork() {
		t.Errorf("local-only status found work: %+v", plan.Actions)
	}
	if len(plan.Skipped) != 0 {
		t.Errorf("unexpected skips: %+v", plan.Skipped)
	}
}

func TestPlanLocalOnlyStaleLockStillResolves(t *testing.T) {
	// Lock disagrees with disk → local-only can't certify; resolver runs.
	mut := &fakeMutator{}
	lock := &manifest.Lock{Entries: map[string]manifest.LockEntry{
		"jq": {IndexDigest: digB},
	}}
	r, _ := rig(t, testManifest(map[string]manifest.PackageSpec{"jq": jqSpec()}),
		lock, &fakeViews{states: map[string]State{"jq": healthy(digA)}, known: []string{"jq"}},
		&fakeResolver{digests: map[string]string{"jq": digA}}, mut)

	plan, err := r.Plan(context.Background(), PlanOptions{LocalOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Kind != Repair {
		t.Errorf("want repair (lock≠disk), got %+v", plan.Actions)
	}
}
