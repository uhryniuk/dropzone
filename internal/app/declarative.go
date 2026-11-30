package app

// Declarative-core CLI: dz sync (#17) and dz status (#19) — the two
// faces of the reconciler (#15). DESIGN.md §4/§5.
//
// Manifest discovery: dz.yaml in the working directory (project scope);
// --global switches to ~/.dropzone/dz.yaml (user scope, default-only
// until project-local manifests land fully with #24). The lock lives
// next to the manifest and is host-local (DESIGN §4) — generated, never
// hand-edited, gitignore-worthy in projects.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/uhryniuk/dropzone/internal/manifest"
	"github.com/uhryniuk/dropzone/internal/reconcile"
)

const (
	globalManifestName = "dz.yaml"
	globalLockName     = "dz.lock.yaml"
)

// resolveManifestScope picks the manifest/lock paths. Project scope
// (cwd) wins when a dz.yaml exists there; --global forces user scope.
func (a *App) resolveManifestScope(global bool) (manifestPath, lockPath string, err error) {
	if global {
		return filepath.Join(a.Config.LocalStorePath, globalManifestName),
			filepath.Join(a.Config.LocalStorePath, globalLockName), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	manifestPath = filepath.Join(cwd, globalManifestName)
	if _, err := os.Stat(manifestPath); err == nil {
		return manifestPath, filepath.Join(cwd, globalLockName), nil
	}
	return "", "", fmt.Errorf(
		"no %s in this directory — cd into a project with one, or run with --global for user scope", globalManifestName)
}

func (a *App) newReconciler(manifestPath, lockPath string) (*reconcile.Reconciler, error) {
	m, err := manifest.LoadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	lock, err := manifest.LoadLock(lockPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if errors.Is(err, os.ErrNotExist) {
		lock = &manifest.Lock{Entries: map[string]manifest.LockEntry{}}
	}
	return &reconcile.Reconciler{
		Manifest: m,
		Lock:     lock,
		Views:    reconcile.StoreViews{PH: a.PackageHandler},
		Resolver: reconcile.RegistryResolver{RM: a.RegistryManager},
		Mutator:  reconcile.HandlerMutator{PH: a.PackageHandler},
		SaveLock: func(l *manifest.Lock) error { return manifest.SaveLock(lockPath, l) },
	}, nil
}

func (a *App) newSyncCommand() *cobra.Command {
	var global, dryRun, assumeYes bool
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Reconcile installed packages to dz.yaml",
		Long: `Converge the machine to the manifest: install what's missing,
update what drifted, repair what's half-state, remove orphans (last,
with confirmation). The lock file is written only after everything
succeeds.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			mPath, lPath, err := a.resolveManifestScope(global)
			if err != nil {
				return err
			}
			r, err := a.newReconciler(mPath, lPath)
			if err != nil {
				return err
			}
			plan, err := r.Plan(cmd.Context(), reconcile.PlanOptions{AllowRemoves: true})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(plan.Skipped) > 0 {
				fmt.Fprintf(out, "Skipped (unresolvable this run):\n")
				for name, why := range plan.Skipped {
					fmt.Fprintf(out, "  %s: %s\n", name, why)
				}
				fmt.Fprintln(out)
			}
			if !plan.HasWork() {
				fmt.Fprintln(out, "Everything up to date.")
				return nil
			}
			renderPlan(out, plan)
			if dryRun {
				fmt.Fprintln(out, "\ndry run — nothing changed.")
				return nil
			}
			if removes := countKind(plan, reconcile.Remove); removes > 0 && !assumeYes {
				fmt.Fprintf(out, "\nRemove %d package(s)? They are on disk but not in the manifest.", removes)
				if !confirm(cmd, "proceed") {
					fmt.Fprintln(out, "aborted — nothing changed.")
					return nil
				}
			}
			if err := r.Apply(cmd.Context(), plan); err != nil {
				return err
			}
			fmt.Fprintf(out, "Synced %s (lock: %s)\n", manifestScopeName(global), lPath)
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Use the user manifest (~/.dropzone/dz.yaml) instead of ./dz.yaml")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print the plan without applying")
	cmd.Flags().BoolVar(&assumeYes, "yes", false, "Assume yes for removal confirmations")
	return cmd
}

func (a *App) newStatusCommand() *cobra.Command {
	var global, checkRegistry, jsonOut bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Drift table: manifest vs lock vs disk",
		Long: `The one drift table (#19). Local-only by default (fast);
--check-registry adds network drift for floating tags.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			mPath, lPath, err := a.resolveManifestScope(global)
			if err != nil {
				return err
			}
			r, err := a.newReconciler(mPath, lPath)
			if err != nil {
				return err
			}
			plan, err := r.Plan(cmd.Context(), reconcile.PlanOptions{AllowRemoves: true, LocalOnly: !checkRegistry})
			if err != nil {
				return err
			}
			if checkRegistry {
				if err := annotateRegistryDrift(cmd.Context(), r, plan); err != nil {
					return err
				}
			}
			out := cmd.OutOrStdout()
			if jsonOut {
				return writeJSON(out, statusJSON(r, plan))
			}
			renderStatus(out, r, plan)
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Use the user manifest (~/.dropzone/dz.yaml)")
	cmd.Flags().BoolVar(&checkRegistry, "check-registry", false, "Check floating tags against the registry (network)")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit machine-readable JSON")
	return cmd
}

// annotateRegistryDrift re-plans NoOp floating entries against the
// registry and upgrades them to Update when upstream moved. Only
// meaningful with --check-registry.
func annotateRegistryDrift(ctx context.Context, r *reconcile.Reconciler, plan *reconcile.Plan) error {
	for i := range plan.Actions {
		a := &plan.Actions[i]
		if a.Kind != reconcile.NoOp || a.Spec.Digest != "" {
			continue
		}
		target, err := r.Resolver.IndexDigest(ctx, a.Spec, a.Name)
		if err != nil {
			plan.Skipped[a.Name] = err.Error()
			continue
		}
		if target != a.Target {
			a.Kind = reconcile.Update
			a.Target = target
			a.Reason = fmt.Sprintf("registry drift: %s → %s", shortDigest(a.Target), shortDigest(target))
		}
	}
	return nil
}

// renderPlan prints the sync plan (also the --dry-run view).
func renderPlan(out io.Writer, plan *reconcile.Plan) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "PACKAGE\tACTION\tDETAIL")
	for _, a := range plan.Actions {
		if a.Kind == reconcile.NoOp {
			continue
		}
		detail := a.Reason
		if a.Target != "" {
			detail += " → " + shortDigest(a.Target)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", a.Name, a.Kind, detail)
	}
	_ = w.Flush()
}

// renderStatus prints the #19 drift table from the plan + lock.
func renderStatus(out io.Writer, r *reconcile.Reconciler, plan *reconcile.Plan) {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSOURCE\tPIN\tSTATE")

	stateOf := func(a reconcile.Action) string {
		switch a.Kind {
		case reconcile.Install:
			return "missing-from-disk"
		case reconcile.Update:
			return a.Reason // drift (registry) / digest drift
		case reconcile.Repair:
			return "repair"
		case reconcile.Remove:
			return "unmanaged-on-disk"
		default:
			if a.Spec.Digest != "" {
				return "pinned"
			}
			return "up-to-date"
		}
	}

	names := make([]string, 0, len(plan.Actions))
	for _, a := range plan.Actions {
		names = append(names, a.Name)
	}
	sort.Strings(names)

	for _, n := range names {
		for _, a := range plan.Actions {
			if a.Name != n {
				continue
			}
			pinned := "tag"
			if a.Spec.Digest != "" {
				pinned = "digest"
			}
			source := a.Spec.Source
			if source == "" {
				source = "-" // removes/unmanaged
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", n, source, pinned, stateOf(a))
		}
	}
	for name, why := range plan.Skipped {
		fmt.Fprintf(w, "%s\t-\t-\tskipped (%s)\n", name, why)
	}
	_ = w.Flush()
}

// statusJSON is the --json shape for scripting.
func statusJSON(r *reconcile.Reconciler, plan *reconcile.Plan) []map[string]string {
	out := []map[string]string{}
	for _, a := range plan.Actions {
		entry := map[string]string{"name": a.Name, "source": a.Spec.Source, "action": string(a.Kind)}
		if a.Spec.Digest != "" {
			entry["pin"] = "digest"
		} else {
			entry["pin"] = "tag"
		}
		out = append(out, entry)
	}
	return out
}

func countKind(plan *reconcile.Plan, kind reconcile.Kind) int {
	n := 0
	for _, a := range plan.Actions {
		if a.Kind == kind {
			n++
		}
	}
	return n
}

func manifestScopeName(global bool) string {
	if global {
		return "user manifest"
	}
	return "project manifest"
}
