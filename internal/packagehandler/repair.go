package packagehandler

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/uhryniuk/dropzone/internal/localstore"
	"github.com/uhryniuk/dropzone/internal/shim"
	"github.com/uhryniuk/dropzone/internal/util"
)

// RepairPackage re-materializes the wrapper and current symlink for an
// already-installed package from its existing digest dir — no pull, no
// network. This is the reconciler's repair action (#15): half-state from
// a crash (metadata present, wrapper/current missing or stale) recovers
// by re-running the tail of the blessed order against the rootfs that is
// already on disk.
func (h *PackageHandler) RepairPackage(name string) error {
	meta, err := h.store.GetMetadata(name)
	if err != nil {
		return err
	}
	if meta.Transport == TransportAppleContainer {
		// Passthrough packages have no rootfs to re-identify — the
		// wrapper is regenerated from metadata (digest-pinned).
		return h.repairPassthrough(name)
	}
	// CurrentDigestDir returns the symlink TARGET (relative to the
	// package dir), not an absolute path — resolve it (same as doctor).
	target, err := h.store.CurrentDigestDir(name)
	if err != nil {
		return err
	}
	digestDir := filepath.Join(h.store.PackagesPath(), name, target)
	rootfs := filepath.Join(digestDir, "rootfs")

	hostOS, hostArch := util.HostOS(), util.HostArch()
	entry, err := shim.IdentifyEntrypoint(meta.Entrypoint, rootfs, hostOS, hostArch)
	if err != nil {
		return err
	}
	var loaderRel string
	if hostOS == "linux" {
		loaderRel, err = shim.FindLoader(rootfs, entry.Path)
		if err != nil {
			return err
		}
	}
	wrapper, err := shim.GenerateWrapper(shim.WrapperInput{
		Name:        name,
		Digest:      meta.IndexDigest,
		PackagesDir: h.store.PackagesPath(),
		Entrypoint:  entry,
		LoaderRel:   loaderRel,
		HostOS:      hostOS,
	})
	if err != nil {
		return err
	}
	if err := h.store.SetCurrent(name, filepath.Base(digestDir)); err != nil {
		return err
	}
	return h.integrator.InstallWrapper(name, wrapper)
}

// Store exposes the local store for read-only views (reconciler adapter).
func (h *PackageHandler) Store() *localstore.LocalStore { return h.store }

// WrapperHealthy reports whether bin/<name> exists and is a dropzone
// wrapper (marker present). A user-written file at that path is NOT ours
// to manage — health=false, and the reconciler must not overwrite it
// blindly; repair goes through InstallWrapper's own refusal rules.
func (h *PackageHandler) WrapperHealthy(name string) bool {
	data, err := os.ReadFile(filepath.Join(h.integrator.BinPath(), name))
	if err != nil {
		return false
	}
	// Match hostintegration's marker semantics: prefix-scan the first
	// five lines (the marker is a comment after #!/bin/sh).
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for line := 0; line < 5 && scanner.Scan(); line++ {
		if strings.HasPrefix(scanner.Text(), shim.Marker) {
			return true
		}
	}
	return false
}

// CurrentHealthy reports whether packages/<name>/current resolves to an
// existing digest dir with a rootfs.
func (h *PackageHandler) CurrentHealthy(name string) bool {
	// CurrentDigestDir returns the symlink target relative to the
	// package dir — resolve against packages/<name>/ (same as doctor).
	target, err := h.store.CurrentDigestDir(name)
	if err != nil {
		return false
	}
	if target == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(h.store.PackagesPath(), name, target, "rootfs"))
	return err == nil && fi.IsDir()
}
