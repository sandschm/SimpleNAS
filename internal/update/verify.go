package update

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// MaxPackageBytes bounds downloads and the unpacked size of a package.
const MaxPackageBytes int64 = 200 << 20

// ParseSHA256SUMS parses the output format of sha256sum/shasum: one
// "<hex>  <name>" per line (a leading "*" marks binary mode and is dropped,
// as is a "./" prefix). The result maps file names to lower-case hex digests.
func ParseSHA256SUMS(r io.Reader) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || len(fields[0]) != 64 {
			continue
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			continue
		}
		name := strings.Join(fields[1:], " ")
		name = strings.TrimPrefix(name, "*")
		name = strings.TrimPrefix(name, "./")
		out[path.Base(name)] = strings.ToLower(fields[0])
	}
	return out
}

// SHA256File returns the lower-case hex digest of a file.
func SHA256File(p string) (string, error) {
	f, err := os.Open(p)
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

// ErrChecksum reports a digest mismatch.
var ErrChecksum = errors.New("checksum mismatch")

// VerifySHA256 compares the digest of path with want (hex, any case).
func VerifySHA256(p, want string) error {
	want = strings.ToLower(strings.TrimSpace(want))
	if len(want) != 64 {
		return fmt.Errorf("%w: invalid expected digest %q", ErrChecksum, want)
	}
	got, err := SHA256File(p)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%w: %s has sha256 %s, expected %s", ErrChecksum, filepath.Base(p), got, want)
	}
	return nil
}

// ErrBadArchive reports an archive that violates the package rules.
var ErrBadArchive = errors.New("invalid package archive")

// Extract unpacks tarGz into dstDir and returns the path of the single
// top-level directory (simplenas-<version>). It rejects absolute paths,
// "..", hard links, device nodes, symlinks that point outside the archive
// and archives whose unpacked size exceeds maxBytes (MaxPackageBytes when
// maxBytes <= 0).
func Extract(tarGz, dstDir string, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		maxBytes = MaxPackageBytes
	}
	f, err := os.Open(tarGz)
	if err != nil {
		return "", err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBadArchive, err)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	var total int64
	top := ""
	type link struct{ name, target string }
	var links []link
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrBadArchive, err)
		}
		name, err := cleanEntry(h.Name)
		if err != nil {
			return "", err
		}
		first := strings.SplitN(name, "/", 2)[0]
		if top == "" {
			top = first
		} else if first != top {
			return "", fmt.Errorf("%w: more than one top-level entry (%q and %q)", ErrBadArchive, top, first)
		}
		if first == name && h.Typeflag != tar.TypeDir {
			return "", fmt.Errorf("%w: top-level entry %q is not a directory", ErrBadArchive, name)
		}
		dst := filepath.Join(dstDir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, os.FileMode(h.Mode).Perm()|0o700); err != nil {
				return "", err
			}
		case tar.TypeReg:
			total += h.Size
			if h.Size < 0 || total > maxBytes {
				return "", fmt.Errorf("%w: unpacked size exceeds %d bytes", ErrBadArchive, maxBytes)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			if err := writeLimited(dst, tr, h.Size, os.FileMode(h.Mode).Perm()); err != nil {
				return "", err
			}
		case tar.TypeSymlink:
			if path.IsAbs(h.Linkname) {
				return "", fmt.Errorf("%w: symlink %q points to absolute path %q", ErrBadArchive, name, h.Linkname)
			}
			resolved := path.Clean(path.Join(path.Dir(name), h.Linkname))
			if resolved == ".." || strings.HasPrefix(resolved, "../") || !strings.HasPrefix(resolved+"/", top+"/") {
				return "", fmt.Errorf("%w: symlink %q escapes the archive (%q)", ErrBadArchive, name, h.Linkname)
			}
			links = append(links, link{dst, h.Linkname})
		case tar.TypeXGlobalHeader:
			continue
		default:
			return "", fmt.Errorf("%w: unsupported entry type %q for %q", ErrBadArchive, string(rune(h.Typeflag)), name)
		}
	}
	if top == "" {
		return "", fmt.Errorf("%w: archive is empty", ErrBadArchive)
	}
	// Symlinks last so that none of them can redirect a later write.
	for _, l := range links {
		_ = os.Remove(l.name)
		if err := os.MkdirAll(filepath.Dir(l.name), 0o755); err != nil {
			return "", err
		}
		if err := os.Symlink(l.target, l.name); err != nil {
			return "", err
		}
	}
	return filepath.Join(dstDir, top), nil
}

// cleanEntry validates an archive member name and returns it in slash form
// without "./" prefixes or trailing slashes.
func cleanEntry(name string) (string, error) {
	if strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("%w: refusing entry %q", ErrBadArchive, name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("%w: refusing path traversal in %q", ErrBadArchive, name)
		}
	}
	n := strings.TrimPrefix(path.Clean("/"+name), "/")
	if n == "" || n == "." {
		return "", fmt.Errorf("%w: refusing entry %q", ErrBadArchive, name)
	}
	return n, nil
}

// writeLimited writes exactly size bytes from r to dst. The header size is
// not trusted beyond the limit check: a short or long member is an error.
func writeLimited(dst string, r io.Reader, size int64, mode os.FileMode) error {
	if mode == 0 {
		mode = 0o644
	}
	_ = os.Remove(dst) // never follow a pre-existing symlink
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, size))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("%w: short member %s", ErrBadArchive, filepath.Base(dst))
	}
	return os.Chmod(dst, mode)
}
