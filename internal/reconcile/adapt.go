package reconcile

// Adapters binding the reconciler's narrow seams to the real store,
// package handler, and registry manager. The materializer stays inside
// packagehandler (#26 rule-of-two): Install below routes through the
// existing blessed-order pipeline — the reconciler orchestrates it, it
// does not reimplement it.

import (
	"context"
	"fmt"
	"time"

	"github.com/uhryniuk/dropzone/internal/manifest"
	"github.com/uhryniuk/dropzone/internal/packagehandler"
	"github.com/uhryniuk/dropzone/internal/registry"
)

// StoreViews adapts *packagehandler.PackageHandler to Views.
type StoreViews struct {
	PH *packagehandler.PackageHandler
}

func (v StoreViews) PackageState(name string) (State, error) {
	st := State{}
	meta, err := v.PH.ListInstalled()
	if err != nil {
		return st, err
	}
	for _, m := range meta {
		if m.Name != name {
			continue
		}
		st.Exists = true
		st.IndexDigest = m.IndexDigest
		st.ChildDigest = m.ChildDigest
		st.Platform = m.Platform
		st.Signer = m.Signer
		break
	}
	if !st.Exists {
		return st, nil
	}
	st.WrapperHealthy = v.PH.WrapperHealthy(name)
	st.CurrentHealthy = v.PH.CurrentHealthy(name)
	return st, nil
}

func (v StoreViews) KnownNames() ([]string, error) {
	return v.PH.Store().ListPackageNames()
}

// RegistryResolver adapts *registry.Manager to Resolver.
type RegistryResolver struct {
	RM *registry.Manager
}

// IndexDigest resolves a manifest spec's source to the tag's index
// digest. Digest pins never reach here (the planner uses spec.Digest
// directly).
func (r RegistryResolver) IndexDigest(ctx context.Context, spec manifest.PackageSpec, name string) (string, error) {
	ref := fmt.Sprintf("%s:%s", spec.Source, spec.Tag)
	resolved, err := r.RM.Resolve(ref)
	if err != nil {
		return "", err
	}
	return r.RM.Digest(ctx, resolved.Registry.Name, resolved.Image, resolved.Tag)
}

// HandlerMutator adapts *packagehandler.PackageHandler to Mutator.
type HandlerMutator struct {
	PH *packagehandler.PackageHandler
}

func (m HandlerMutator) Install(ctx context.Context, name string, spec manifest.PackageSpec) (manifest.LockEntry, error) {
	ref := spec.Source
	if spec.Digest != "" {
		ref += "@" + spec.Digest
	} else {
		ref += ":" + spec.Tag
	}
	_, err := m.PH.InstallPackage(ctx, ref, packagehandler.InstallOptions{
		As:            name,
		AllowUnsigned: !spec.IsSignedRequired(),
		// The reconciler is the update path; never bounce off the
		// already-installed guard — the plan already decided this is
		// wanted.
		Force: true,
	})
	if err != nil {
		return manifest.LockEntry{}, err
	}
	meta, err := m.PH.Store().GetMetadata(name)
	if err != nil {
		return manifest.LockEntry{}, fmt.Errorf("post-install metadata read: %w", err)
	}
	return manifest.LockEntry{
		IndexDigest: meta.IndexDigest,
		ChildDigest: meta.ChildDigest,
		Platform:    meta.Platform,
		VerifiedBy:  meta.Signer,
		InstalledAt: time.Now().UTC(),
	}, nil
}

func (m HandlerMutator) Repair(name string) error {
	return m.PH.RepairPackage(name)
}

func (m HandlerMutator) Remove(name string) error {
	return m.PH.RemovePackage(name)
}
