package app

// dz import (#21): migrate legacy v0.1/v0.2 installs (metadata.json
// only) into the declarative model without re-pulling or losing
// rollback state. DESIGN.md §4/§5; ticket acceptance: after import,
// `dz status` reports zero unmanaged packages.

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/uhryniuk/dropzone/internal/localstore"
	"github.com/uhryniuk/dropzone/internal/manifest"
)

// loadOrCreateForImport loads both declarative files; a missing
// manifest is created fresh (import IS the bootstrap for legacy hosts).
func (a *App) loadOrCreateForImport(mPath, lPath string) (*manifest.Manifest, *manifest.Lock, error) {
	mf, err := manifest.LoadManifest(mPath)
	if errors.Is(err, os.ErrNotExist) {
		mf = &manifest.Manifest{SchemaVersion: manifest.CurrentSchemaVersion,
			Packages: map[string]manifest.PackageSpec{}}
	} else if err != nil {
		return nil, nil, err
	}
	lock, err := manifest.LoadLock(lPath)
	if errors.Is(err, os.ErrNotExist) {
		lock = &manifest.Lock{Entries: map[string]manifest.LockEntry{}}
	} else if err != nil {
		return nil, nil, err
	}
	return mf, lock, nil
}

func (a *App) newImportCommand() *cobra.Command {
	var global, dryRun bool
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Migrate existing installs into dz.yaml + dz.lock.yaml",
		Long: `Scan installed packages and write the declarative state for
them: manifest entries (source + tag/digest) and lock entries (what was
actually resolved and verified). No pulls, no network — the lock
records what is already on disk. After import, dz status is clean and
dz sync is a no-op.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Import BOOTSTRAPS the manifest — that is its purpose for
			// legacy hosts (no dz.yaml exists yet). Default project
			// scope writes ./dz.yaml; --global writes ~/.dropzone/dz.yaml.
			mPath, lPath, err := a.resolveManifestScopeForUse(global)
			if err != nil {
				return err
			}
			metas, err := a.PackageHandler.ListInstalled()
			if err != nil {
				return err
			}
			if len(metas) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "Nothing installed — nothing to import.")
				return nil
			}
			sort.Slice(metas, func(i, j int) bool { return metas[i].Name < metas[j].Name })

			mf, lock, err := a.loadOrCreateForImport(mPath, lPath)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			warnings := []string{}
			imported := 0
			for _, m := range metas {
				if _, managed := mf.Packages[m.Name]; managed {
					fmt.Fprintf(out, "%s: already in manifest — skipped\n", m.Name)
					continue
				}
				key, spec, warn := importKey(m, mf)
				if warn != "" {
					warnings = append(warnings, warn)
				}
				mf.Packages[key] = spec
				if lock.Entries == nil {
					lock.Entries = map[string]manifest.LockEntry{}
				}
				if _, has := lock.Entries[key]; !has {
					lock.Entries[key] = importLockEntry(m)
				}
				imported++
				fmt.Fprintf(out, "%s: %s\n", key, sourceWithVersion(spec))
			}

			if len(warnings) > 0 {
				fmt.Fprintln(out, "\nWarnings:")
				for _, w := range warnings {
					fmt.Fprintf(out, "  %s\n", w)
				}
			}
			if dryRun {
				fmt.Fprintln(out, "\ndry run — nothing written. Would-be manifest:")
				data, err := manifest.MarshalManifest(mf)
				if err != nil {
					return err
				}
				fmt.Fprintln(out, strings.TrimRight(string(data), "\n"))
				return nil
			}
			if err := manifest.SaveManifest(mPath, mf); err != nil {
				return err
			}
			if err := manifest.SaveLock(lPath, lock); err != nil {
				return err
			}
			fmt.Fprintf(out, "\nImported %d package(s) into %s\n", imported, mPath)
			fmt.Fprintln(out, "Next: dz status (should be clean), dz sync (should be a no-op).")
			return nil
		},
	}
	cmd.Flags().BoolVar(&global, "global", false, "Import into ~/.dropzone/dz.yaml (user scope)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print the would-be manifest without writing")
	return cmd
}

// importKey derives the manifest key; legacy multi-source same-basename
// installs get a source-qualified key with a warning (ticket #21).
func importKey(m localstore.PackageMetadata, mf *manifest.Manifest) (string, manifest.PackageSpec, string) {
	image := m.Image
	if image == "" {
		image = m.Name // very old metadata without Image
	}
	source := m.Registry
	if source != "" {
		source = source + "/" + image
	} else {
		source = image
	}
	key := m.Name
	warn := ""
	if _, exists := mf.Packages[key]; exists {
		key = strings.NewReplacer("/", "-", ":", "-").Replace(source)
		warn = fmt.Sprintf("name collision on %q — imported as %q (source-qualified)", m.Name, key)
	}
	spec := manifest.PackageSpec{Source: source}
	if m.PinnedDigest != "" {
		spec.Digest = m.PinnedDigest // explicit historical pin stays a pin
	} else {
		spec.Tag = m.Tag
		if spec.Tag == "" {
			spec.Tag = "latest"
		}
	}
	if !m.SignatureVerified {
		f := false
		spec.RequireSigned = &f // historical fact: this install was unsigned
	}
	return key, spec, warn
}

// importLockEntry records what is on disk (no network — the lock
// describes reality, and reality is the digest dirs already present).
func importLockEntry(m localstore.PackageMetadata) manifest.LockEntry {
	return manifest.LockEntry{
		IndexDigest: m.IndexDigest,
		ChildDigest: m.ChildDigest,
		Platform:    m.Platform,
		VerifiedBy:  m.Signer,
		InstalledAt: m.InstalledAt,
	}
}
