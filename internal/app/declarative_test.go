package app

import (
	"bytes"
	"strings"
	"testing"

	"github.com/uhryniuk/dropzone/internal/manifest"
	"github.com/uhryniuk/dropzone/internal/reconcile"
)

func planFor(actions ...reconcile.Action) *reconcile.Plan {
	return &reconcile.Plan{Actions: actions, Skipped: map[string]string{}}
}

func TestRenderPlanOmitsNoOps(t *testing.T) {
	var out bytes.Buffer
	renderPlan(&out, planFor(
		reconcile.Action{Kind: reconcile.NoOp, Name: "fine"},
		reconcile.Action{Kind: reconcile.Install, Name: "jq", Reason: "not installed", Target: "sha256:aa…"},
		reconcile.Action{Kind: reconcile.Remove, Name: "ghost", Reason: "not in manifest"},
	))
	got := out.String()
	if strings.Contains(got, "fine") {
		t.Errorf("no-op rendered in plan:\n%s", got)
	}
	for _, want := range []string{"jq", "install", "ghost", "remove"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestRenderStatusStates(t *testing.T) {
	var out bytes.Buffer
	r := &reconcile.Reconciler{Lock: &manifest.Lock{Entries: map[string]manifest.LockEntry{}}}
	renderStatus(&out, r, planFor(
		reconcile.Action{Kind: reconcile.NoOp, Name: "ok", Spec: manifest.PackageSpec{Source: "chainguard/jq", Tag: "latest"}},
		reconcile.Action{Kind: reconcile.NoOp, Name: "pinned", Spec: manifest.PackageSpec{Source: "chainguard/jq", Digest: "sha256:aa"}},
		reconcile.Action{Kind: reconcile.Install, Name: "gone", Spec: manifest.PackageSpec{Source: "chainguard/crane", Tag: "latest"}},
		reconcile.Action{Kind: reconcile.Update, Name: "drift", Spec: manifest.PackageSpec{Source: "chainguard/yq", Tag: "latest"}, Reason: "registry drift: a → b"},
		reconcile.Action{Kind: reconcile.Remove, Name: "ghost", Reason: "not in manifest"},
	))
	got := out.String()
	for _, want := range []string{"up-to-date", "pinned", "missing-from-disk", "registry drift", "unmanaged-on-disk"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing state %q in:\n%s", want, got)
		}
	}
}

func TestStatusJSONShape(t *testing.T) {
	r := &reconcile.Reconciler{Lock: &manifest.Lock{Entries: map[string]manifest.LockEntry{}}}
	rows := statusJSON(r, planFor(
		reconcile.Action{Kind: reconcile.NoOp, Name: "ok", Spec: manifest.PackageSpec{Source: "s", Digest: "sha256:x"}},
	))
	if len(rows) != 1 || rows[0]["name"] != "ok" || rows[0]["pin"] != "digest" || rows[0]["action"] != "no-op" {
		t.Errorf("json rows: %+v", rows)
	}
}
