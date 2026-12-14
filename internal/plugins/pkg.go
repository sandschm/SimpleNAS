package plugins

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"simplenas/pkg/pluginapi"
)

// Package limits.
const (
	MaxPackageBytes   = 500 << 20 // extracted
	MaxManifestBytes  = 256 << 10
	manifestFileName  = "plugin.json"
	defaultDirMode    = 0o755
	defaultFileMode   = 0o644
	defaultExecMode   = 0o755
	maxPackageEntries = 20000
)

// ErrBadPackage marks package format and safety violations.
var ErrBadPackage = errors.New("invalid plugin package")

func badPkg(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrBadPackage, fmt.Sprintf(format, a...))
}

// SHA256File returns the hex digest of a file.
func SHA256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifySHA256 compares the digest of path with want (hex, case-insensitive;
// a "<hex>  <name>" line as written by sha256sum is accepted too).
func VerifySHA256(path, want string) error {
	want = strings.ToLower(strings.TrimSpace(want))
	if i := strings.IndexAny(want, " \t"); i > 0 {
		want = want[:i]
	}
	if len(want) != 64 {
		return badPkg("checksum %q is not a SHA-256 digest", want)
	}
	got, err := SHA256File(path)
	if err != nil {
		return err
	}
	if got != want {
		return badPkg("checksum mismatch: archive has %s, expected %s", got, want)
	}
	return nil
}

// splitRoot returns the top-level directory of an archive entry and the
// remainder. Entries may be written with or without a leading "./".
func splitRoot(name string) (root, rest string, ok bool) {
	name = strings.TrimPrefix(filepath.ToSlash(name), "./")
	name = strings.TrimSuffix(name, "/")
	if name == "" || name == "." {
		return "", "", false
	}
	parts := strings.SplitN(name, "/", 2)
	root = parts[0]
	if len(parts) == 2 {
		rest = parts[1]
	}
	return root, rest, true
}

// Inspect reads and validates the manifest of a package without extracting
// it and returns the manifest plus the archive's root directory name.
func Inspect(tarGz string) (*pluginapi.Manifest, error) {
	f, err := os.Open(tarGz)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, badPkg("not a gzip archive: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	root := ""
	var manifest *pluginapi.Manifest
	entries := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, badPkg("corrupt tar: %v", err)
		}
		entries++
		if entries > maxPackageEntries {
			return nil, badPkg("too many entries")
		}
		r, rest, ok := splitRoot(h.Name)
		if !ok {
			continue
		}
		if root == "" {
			root = r
		} else if r != root {
			return nil, badPkg("archive must contain exactly one top-level directory (found %q and %q)", root, r)
		}
		if rest == manifestFileName && h.Typeflag == tar.TypeReg {
			if h.Size > MaxManifestBytes {
				return nil, badPkg("manifest too large")
			}
			data, err := io.ReadAll(io.LimitReader(tr, MaxManifestBytes))
			if err != nil {
				return nil, err
			}
			manifest, err = pluginapi.ParseManifest(data)
			if err != nil {
				return nil, err
			}
		}
	}
	if manifest == nil {
		return nil, badPkg("%s missing in the archive's top-level directory", manifestFileName)
	}
	if root != manifest.ID {
		return nil, badPkg("top-level directory %q must equal the plugin id %q", root, manifest.ID)
	}
	return manifest, nil
}

// Extract unpacks tarGz into destParent/<id>.new (replacing a stale one)
// and returns that directory. The archive must pass Inspect; every entry
// is checked for traversal, symlinks must stay inside the package, device
// and other special files are rejected, and the total size is limited.
func Extract(tarGz, destParent string) (dir string, m *pluginapi.Manifest, err error) {
	m, err = Inspect(tarGz)
	if err != nil {
		return "", nil, err
	}
	dir = filepath.Join(destParent, m.ID+".new")
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, defaultDirMode); err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	f, err := os.Open(tarGz)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		cleanup()
		return "", nil, badPkg("not a gzip archive: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cleanup()
			return "", nil, badPkg("corrupt tar: %v", err)
		}
		_, rest, ok := splitRoot(h.Name)
		if !ok || rest == "" {
			continue // the root directory itself
		}
		if strings.Contains(rest, "..") || filepath.IsAbs(rest) {
			cleanup()
			return "", nil, badPkg("entry %q escapes the package", h.Name)
		}
		target := filepath.Join(dir, filepath.FromSlash(rest))
		if !strings.HasPrefix(target, dir+string(filepath.Separator)) {
			cleanup()
			return "", nil, badPkg("entry %q escapes the package", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, defaultDirMode); err != nil {
				cleanup()
				return "", nil, err
			}
		case tar.TypeReg:
			total += h.Size
			if total > MaxPackageBytes {
				cleanup()
				return "", nil, badPkg("package exceeds %d MB", MaxPackageBytes>>20)
			}
			if err := os.MkdirAll(filepath.Dir(target), defaultDirMode); err != nil {
				cleanup()
				return "", nil, err
			}
			mode := os.FileMode(defaultFileMode)
			if h.Mode&0o111 != 0 {
				mode = defaultExecMode
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
			if err != nil {
				cleanup()
				return "", nil, err
			}
			if _, err := io.Copy(out, io.LimitReader(tr, h.Size)); err != nil {
				out.Close()
				cleanup()
				return "", nil, err
			}
			out.Close()
		case tar.TypeSymlink:
			link := h.Linkname
			if filepath.IsAbs(link) {
				cleanup()
				return "", nil, badPkg("symlink %q points outside the package", h.Name)
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(target), link))
			if !strings.HasPrefix(resolved, dir+string(filepath.Separator)) {
				cleanup()
				return "", nil, badPkg("symlink %q points outside the package", h.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), defaultDirMode); err != nil {
				cleanup()
				return "", nil, err
			}
			_ = os.Remove(target)
			if err := os.Symlink(link, target); err != nil {
				cleanup()
				return "", nil, err
			}
		default:
			cleanup()
			return "", nil, badPkg("entry %q has unsupported type %q", h.Name, string(h.Typeflag))
		}
	}
	execPath := filepath.Join(dir, filepath.FromSlash(m.Exec))
	st, err := os.Stat(execPath)
	if err != nil || !st.Mode().IsRegular() {
		cleanup()
		return "", nil, badPkg("exec %q is not a regular file in the package", m.Exec)
	}
	_ = os.Chmod(execPath, defaultExecMode)
	if m.UI.Mode == "iframe" {
		entry := m.UI.Entry
		if entry == "" {
			entry = "ui/index.html"
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(entry))); err != nil {
			cleanup()
			return "", nil, badPkg("ui.entry %q missing in the package", entry)
		}
	}
	return dir, m, nil
}

// ReadInstalledManifest loads plugin.json of an installed plugin.
func ReadInstalledManifest(pluginDir string) (*pluginapi.Manifest, error) {
	data, err := os.ReadFile(filepath.Join(pluginDir, manifestFileName))
	if err != nil {
		return nil, err
	}
	return pluginapi.ParseManifest(data)
}
