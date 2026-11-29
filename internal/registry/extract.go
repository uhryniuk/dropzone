package registry

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// errEscapesDest is returned when a tar entry's path — after resolving
// any symlinks recorded from earlier entries — would land outside the
// extraction directory. Fail closed: the entry aborts the extraction.
var errEscapesDest = errors.New("tar entry path escapes extraction root")

// maxSymlinkSplices bounds symlink resolution during extraction. Real
// rootfs chains are short; anything deeper is a loop or an attack.
const maxSymlinkSplices = 40

// extractTar reads a tar stream and writes its entries into dest. The tar
// is expected to be a pre-flattened rootfs (whiteouts already applied by
// go-containerregistry's mutate.Extract), so this function only has to
// materialize files, directories, and links safely.
//
// Safety properties:
//   - Entry paths that escape dest (via "../" or absolute paths) are rejected.
//   - Symlink entries are recorded; any later entry whose path traverses a
//     recorded symlink is resolved through it, and if the resolved path
//     escapes dest the entry is rejected (errEscapesDest). This closes the
//     symlink-parent escape: [symlink esc -> ../../.., file esc/pwned] can
//     no longer write outside dest. See issue #2.
//   - Absolute symlink targets are interpreted relative to the extraction
//     root (rootfs semantics: "/bin" means "<dest>/bin"), matching how the
//     shim resolves entrypoint symlinks inside an unpacked rootfs.
//   - Hardlink targets are resolved through the same symlink map and must
//     stay inside dest.
//   - File modes are masked to 0o777. Setuid/setgid/sticky bits are dropped
//     per BACKBURNER.md.
//   - UID/GID in tar headers are ignored; everything is owned by the user
//     running dz.
//   - Device and FIFO entries are skipped silently.
func extractTar(r io.Reader, dest string) error {
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("create dest: %w", err)
	}
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("resolve dest: %w", err)
	}

	e := &tarExtractor{dest: destAbs, symlinks: map[string]string{}}

	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}

		rel, err := safeJoin(destAbs, hdr.Name)
		if err != nil {
			return fmt.Errorf("tar entry %q: %w", hdr.Name, err)
		}
		rel, err = filepath.Rel(destAbs, rel)
		if err != nil {
			return fmt.Errorf("tar entry %q: %w", hdr.Name, err)
		}

		mode := os.FileMode(hdr.Mode) & 0o777

		switch hdr.Typeflag {
		case tar.TypeDir:
			resolved, err := e.resolvePath(rel)
			if err != nil {
				return fmt.Errorf("tar entry %q: %w", hdr.Name, err)
			}
			// A dir overwriting a recorded symlink replaces the leaf:
			// remove the link, un-record it, then create the real dir.
			for _, key := range []string{resolved, rel} {
				if _, recorded := e.symlinks[key]; recorded {
					_ = os.Remove(filepath.Join(destAbs, key))
					delete(e.symlinks, key)
				}
			}
			if err := os.MkdirAll(filepath.Join(destAbs, resolved), mode|0o700); err != nil {
				return fmt.Errorf("mkdir %s: %w", hdr.Name, err)
			}

		case tar.TypeReg, tar.TypeRegA:
			resolved, err := e.resolvePath(rel)
			if err != nil {
				return fmt.Errorf("tar entry %q: %w", hdr.Name, err)
			}
			// A regular file overwriting a recorded symlink (or sitting at
			// a path that was a symlink) un-records it.
			delete(e.symlinks, resolved)
			if resolved != rel {
				delete(e.symlinks, rel)
			}
			abs := filepath.Join(destAbs, resolved)
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return fmt.Errorf("mkdir parent of %s: %w", hdr.Name, err)
			}
			if err := writeFile(abs, tr, mode); err != nil {
				return fmt.Errorf("write %s: %w", hdr.Name, err)
			}

		case tar.TypeSymlink:
			resolved, err := e.resolvePath(rel)
			if err != nil {
				return fmt.Errorf("tar entry %q: %w", hdr.Name, err)
			}
			abs := filepath.Join(destAbs, resolved)
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return fmt.Errorf("mkdir parent of %s: %w", hdr.Name, err)
			}
			// Overwrite any existing entry at the target path.
			_ = os.Remove(abs)
			if err := os.Symlink(hdr.Linkname, abs); err != nil {
				return fmt.Errorf("symlink %s: %w", hdr.Name, err)
			}
			normalized := normalizeLinkTarget(filepath.Dir(resolved), hdr.Linkname)
			e.symlinks[resolved] = normalized
			if resolved != rel {
				// The entry landed at a spliced location; record both
				// spellings so later entries referencing either resolve.
				e.symlinks[rel] = normalized
			}

		case tar.TypeLink:
			// Resolve both the link source and its destination through
			// the symlink map; both must stay inside dest.
			linkRel, err := safeJoin(destAbs, hdr.Linkname)
			if err != nil {
				return fmt.Errorf("hardlink target %q: %w", hdr.Linkname, err)
			}
			linkRel, err = filepath.Rel(destAbs, linkRel)
			if err != nil {
				return fmt.Errorf("hardlink target %q: %w", hdr.Linkname, err)
			}
			resolvedTarget, err := e.resolvePath(linkRel)
			if err != nil {
				return fmt.Errorf("hardlink target %q: %w", hdr.Linkname, err)
			}
			resolved, err := e.resolvePath(rel)
			if err != nil {
				return fmt.Errorf("tar entry %q: %w", hdr.Name, err)
			}
			absTarget := filepath.Join(destAbs, resolvedTarget)
			abs := filepath.Join(destAbs, resolved)
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return fmt.Errorf("mkdir parent of %s: %w", hdr.Name, err)
			}
			_ = os.Remove(abs)
			if err := os.Link(absTarget, abs); err != nil {
				return fmt.Errorf("hardlink %s: %w", hdr.Name, err)
			}

		case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			// Skip special files. Not useful for host install; cannot be
			// created without root on most systems anyway.
			continue

		default:
			// Unknown types: skip rather than fail. Includes PAX globals,
			// GNU extensions we don't care about, etc.
			continue
		}
	}
}

// tarExtractor tracks symlinks recorded from earlier entries so later
// entries traversing them can be resolved and contained.
type tarExtractor struct {
	dest string
	// symlinks maps cleaned dest-relative paths of symlinks created so
	// far to their normalized (dest-relative) targets. Targets may point
	// outside dest ("../../x") — that's fine as a leaf; only traversal
	// through them is rejected.
	symlinks map[string]string
}

// resolvePath splices recorded symlinks into rel (a cleaned dest-relative
// path) and returns the final dest-relative path the OS would actually
// land on. Only INTERIOR components are spliced: a recorded symlink that
// is the full path itself is being replaced by this entry, not traversed,
// so the caller creates at rel directly (and updates the map). Rejects
// resolutions that escape dest with errEscapesDest.
func (e *tarExtractor) resolvePath(rel string) (string, error) {
	current := filepath.Clean(rel)
	for hop := 0; hop < maxSymlinkSplices; hop++ {
		if current == "." || current == "" {
			return "", errEscapesDest
		}
		parts := strings.Split(current, "/")
		spliceAt := -1
		for i := 0; i < len(parts)-1; i++ {
			prefix := strings.Join(parts[:i+1], "/")
			if _, ok := e.symlinks[prefix]; ok {
				spliceAt = i
				break
			}
		}
		if spliceAt == -1 {
			// No interior symlinks: either a plain path or a leaf
			// replacement of a recorded symlink. Either way, create at
			// the path as given (after containment check).
			if escapesDest(current) {
				return "", errEscapesDest
			}
			return current, nil
		}
		// Splice the symlink's target in place of its path component.
		target := e.symlinks[strings.Join(parts[:spliceAt+1], "/")]
		var spliced []string
		spliced = append(spliced, parts[:spliceAt]...)
		spliced = append(spliced, strings.Split(target, "/")...)
		spliced = append(spliced, parts[spliceAt+1:]...)
		current = filepath.Clean(strings.Join(spliced, "/"))
	}
	return "", fmt.Errorf("symlink chain too deep (>%d splices)", maxSymlinkSplices)
}

// normalizeLinkTarget converts a tar symlink target into a cleaned
// dest-relative form. Absolute targets are rootfs-root-relative
// ("/bin" → "bin"); relative targets resolve against the link's
// directory. The result may start with "../" (pointing outside dest) —
// legal as a leaf, rejected on traversal by resolvePath.
func normalizeLinkTarget(linkDir, target string) string {
	if strings.HasPrefix(target, "/") {
		stripped := strings.TrimPrefix(target, "/")
		if stripped == "" {
			return "."
		}
		return filepath.Clean(stripped)
	}
	return filepath.Clean(filepath.Join(linkDir, target))
}

// escapesDest reports whether a cleaned dest-relative path lands outside
// the extraction root.
func escapesDest(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, "../")
}

// writeFile creates target with the given mode and copies data from r.
// The file is closed before returning to release the descriptor.
func writeFile(target string, r io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, cerr := io.Copy(f, r)
	if err := f.Close(); err != nil && cerr == nil {
		cerr = err
	}
	return cerr
}

// safeJoin returns filepath.Join(base, name) but refuses to return a path
// that resolves outside base. Protects against tar entries whose names
// contain "../" sequences or absolute paths.
func safeJoin(baseAbs, name string) (string, error) {
	// Reject absolute entry names outright. Tar entries should be relative
	// to the archive root; an absolute path is either a mistake or an attack.
	if filepath.IsAbs(name) {
		return "", errors.New("absolute path in tar entry")
	}
	cleaned := filepath.Clean(filepath.Join(baseAbs, name))
	if cleaned != baseAbs && !strings.HasPrefix(cleaned, baseAbs+string(os.PathSeparator)) {
		return "", errors.New("path escapes destination")
	}
	return cleaned, nil
}
