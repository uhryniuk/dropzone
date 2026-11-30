package app

// dz use (#16): mise-style pin command — manifest edit + reconcile that
// entry. Switch semantics: same key, different source = allowed, diff
// printed (old digest dirs retained via retention; dz rollback stays
// available). DESIGN.md §5; ref grammar from internal/ref (#13).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/uhryniuk/dropzone/internal/manifest"
	"github.com/uhryniuk/dropzone/internal/reconcile"
	"github.com/uhryniuk/dropzone/internal/ref"
)

func (a *App) newUseCommand() *cobra.Command {
	var asName string
	var allowUnsigned, globalFlag bool
	cmd := &cobra.Command{
		Use:   "use <ref>",
		Short: "Install a tool and pin it in dz.yaml (mise-style)",
		Long: `Parse the reference (name@tag, ghcr:org/img@v2, digest pins —
internal/ref grammar), upsert it into the manifest, and reconcile just
that entry. Same key + different source is a switch: the diff is printed
and the old digest dirs are retained (dz rollback stays available).

Scope: ./dz.yaml when present; --global for ~/.dropzone/dz.yaml. A
missing manifest is created.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runUse(cmd, args[0], useOptions{
				As:            asName,
				AllowUnsigned: allowUnsigned,
				Global:        globalFlag,
			})
		},
	}
	cmd.Flags().StringVar(&asName, "as", "", "Local name for the tool (default: image basename)")
	cmd.Flags().BoolVar(&allowUnsigned, "allow-unsigned", false, "Install without signature verification (recorded as require_signed: false)")
	cmd.Flags().BoolVar(&globalFlag, "global", false, "Pin into ~/.dropzone/dz.yaml instead of ./dz.yaml")
	return cmd
}

type useOptions struct {
	As            string
	AllowUnsigned bool
	Global        bool
}

// useSpecFromRef derives the manifest key + spec from a parsed ref.
// source is stored alias-expanded (ghcr:org/img → ghcr.io/org/img) so
// the manifest never depends on alias config later.
func useSpecFromRef(p *ref.ParsedRef, opts useOptions) (key string, spec manifest.PackageSpec) {
	source := p.Image
	if p.RegistryHint != "" {
		source = p.RegistryHint + "/" + p.Image
	}
	key = opts.As
	if key == "" {
		key = p.Image
		if i := strings.LastIndex(key, "/"); i >= 0 {
			key = key[i+1:]
		}
	}
	spec = manifest.PackageSpec{Source: source}
	if p.Digest != "" {
		spec.Digest = p.Digest
	} else {
		spec.Tag = p.Tag // "latest" default from the parser
	}
	if opts.AllowUnsigned {
		f := false
		spec.RequireSigned = &f
	}
	return key, spec
}

// runUse: parse → upsert manifest → reconcile that entry → summary.
func (a *App) runUse(cmd *cobra.Command, input string, opts useOptions) error {
	parsed, err := ref.ParseRef(input)
	if err != nil {
		return fmt.Errorf("parse %q: %w", input, err)
	}
	key, spec := useSpecFromRef(parsed, opts)

	mPath, lPath, err := a.resolveManifestScopeForUse(opts.Global)
	if err != nil {
		// No manifest in scope — create one (mise bootstraps too).
		if opts.Global {
			return err
		}
		cwd, cwdErr := os.Getwd()
		if cwdErr != nil {
			return cwdErr
		}
		mPath = filepath.Join(cwd, manifest.ManifestFile)
		lPath = filepath.Join(cwd, manifest.LockFile)
	}

	mf, err := manifest.LoadManifest(mPath)
	if errors.Is(err, os.ErrNotExist) {
		mf = &manifest.Manifest{SchemaVersion: manifest.CurrentSchemaVersion,
			Packages: map[string]manifest.PackageSpec{}}
	} else if err != nil {
		return err
	}

	// Switch detection: same key, different source.
	out := cmd.OutOrStdout()
	if prev, exists := mf.Packages[key]; exists && prev.Source != spec.Source {
		fmt.Fprintf(out, "%s: %s → %s (switch)\n", key, sourceWithVersion(prev), sourceWithVersion(spec))
	}

	if mf.Packages == nil {
		mf.Packages = map[string]manifest.PackageSpec{}
	}
	mf.Packages[key] = spec
	if err := manifest.SaveManifest(mPath, mf); err != nil {
		return err
	}
	fmt.Fprintf(out, "Pinned %s → %s in %s\n", key, sourceWithVersion(spec), mPath)

	// Reconcile ONLY this entry: single-entry manifest for planning,
	// real lock for state (use must never remove orphans — that's sync).
	lock, err := manifest.LoadLock(lPath)
	if errors.Is(err, os.ErrNotExist) {
		lock = &manifest.Lock{Entries: map[string]manifest.LockEntry{}}
	} else if err != nil {
		return err
	}
	r := &reconcile.Reconciler{
		Manifest: &manifest.Manifest{SchemaVersion: manifest.CurrentSchemaVersion,
			Packages: map[string]manifest.PackageSpec{key: spec}},
		Lock:     lock,
		Views:    reconcile.StoreViews{PH: a.PackageHandler},
		Resolver: reconcile.RegistryResolver{RM: a.RegistryManager},
		Mutator:  reconcile.HandlerMutator{PH: a.PackageHandler},
		SaveLock: func(l *manifest.Lock) error { return manifest.SaveLock(lPath, l) },
	}
	plan, err := r.Plan(context.Background(), reconcile.PlanOptions{AllowRemoves: false})
	if err != nil {
		return err
	}
	for name, why := range plan.Skipped {
		return fmt.Errorf("%s: %s", name, why)
	}
	if err := r.Apply(context.Background(), plan); err != nil {
		return err
	}

	// Verification summary + rollback hint.
	entry := r.Lock.Entries[key]
	if entry.IndexDigest != "" {
		verified := entry.VerifiedBy
		if verified == "" {
			verified = "UNSIGNED"
		}
		fmt.Fprintf(out, "Installed %s @ %s (%s, %s)\n", key, shortDigest(entry.IndexDigest), entry.Platform, verified)
		fmt.Fprintf(out, "Rollback any time: dz rollback %s\n", key)
	}
	return nil
}

// sourceWithVersion renders a spec as source:tag or source@digest.
func sourceWithVersion(s manifest.PackageSpec) string {
	if s.Digest != "" {
		return s.Source + "@" + shortDigest(s.Digest)
	}
	return s.Source + ":" + s.Tag
}

// resolveManifestScopeForUse differs from sync/status: use BOOTSTRAPS a
// project manifest when absent, so only --global resolution can fail.
func (a *App) resolveManifestScopeForUse(global bool) (string, string, error) {
	if global {
		return filepath.Join(a.Config.LocalStorePath, manifest.ManifestFile),
			filepath.Join(a.Config.LocalStorePath, manifest.LockFile), nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	return filepath.Join(cwd, manifest.ManifestFile), filepath.Join(cwd, manifest.LockFile), nil
}
