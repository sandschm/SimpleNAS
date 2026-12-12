// Package files implements the web file manager on top of shares and
// home directories.
package files

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"simplenas/internal/auth"
	"simplenas/internal/shares"
)

// Root is a browsable top-level location.
type Root struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Writable bool   `json:"writable"`
	Kind     string `json:"kind"` // share | home
}

// Entry is a directory listing item.
type Entry struct {
	Name    string `json:"name"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"`
	Mode    string `json:"mode"`
	Link    bool   `json:"symlink"`
}

// Errors.
var (
	ErrForbidden = errors.New("access denied")
	ErrBadPath   = errors.New("invalid path")
	ErrNotFound  = errors.New("not found")
)

// Service resolves roots and performs file operations.
type Service struct {
	shares *shares.Service
}

// New creates a service.
func New(s *shares.Service) *Service { return &Service{shares: s} }

// Roots lists locations the principal may browse.
func (s *Service) Roots(p auth.Principal) ([]Root, error) {
	list, err := s.shares.List()
	if err != nil {
		return nil, err
	}
	var roots []Root
	if p.Home != "" && !p.Local {
		roots = append(roots, Root{ID: "home", Name: "Home (" + p.Username + ")", Path: p.Home, Writable: true, Kind: "home"})
	}
	for _, sh := range list {
		if !sh.Enabled || !sh.Exists {
			continue
		}
		read, write := sh.Access(p.Username, p.Groups)
		if p.IsAdmin() {
			read, write = true, true
		}
		if !read {
			continue
		}
		roots = append(roots, Root{ID: "share:" + sh.ID, Name: sh.Name, Path: sh.Path, Writable: write, Kind: "share"})
	}
	sort.Slice(roots, func(i, j int) bool {
		if roots[i].Kind != roots[j].Kind {
			return roots[i].Kind == "home"
		}
		return strings.ToLower(roots[i].Name) < strings.ToLower(roots[j].Name)
	})
	if roots == nil {
		roots = []Root{}
	}
	return roots, nil
}

func (s *Service) root(p auth.Principal, id string) (Root, error) {
	roots, err := s.Roots(p)
	if err != nil {
		return Root{}, err
	}
	for _, r := range roots {
		if r.ID == id {
			return r, nil
		}
	}
	return Root{}, ErrForbidden
}

// Resolve maps (root, relative path) to an absolute path inside the root.
func (s *Service) Resolve(p auth.Principal, rootID, rel string) (string, Root, error) {
	r, err := s.root(p, rootID)
	if err != nil {
		return "", r, err
	}
	abs, err := join(r.Path, rel)
	if err != nil {
		return "", r, err
	}
	return abs, r, nil
}

// join safely joins rel onto base, refusing escapes (including symlinks).
func join(base, rel string) (string, error) {
	rel = strings.TrimPrefix(filepath.Clean("/"+rel), "/")
	abs := filepath.Join(base, rel)
	if abs != base && !strings.HasPrefix(abs, base+string(filepath.Separator)) {
		return "", ErrBadPath
	}
	// Resolve symlinks of the existing part and verify it stays inside.
	check := abs
	for {
		if _, err := os.Lstat(check); err == nil {
			break
		}
		parent := filepath.Dir(check)
		if parent == check {
			break
		}
		check = parent
	}
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	realCheck, err := filepath.EvalSymlinks(check)
	if err != nil {
		return "", err
	}
	if realCheck != realBase && !strings.HasPrefix(realCheck, realBase+string(filepath.Separator)) {
		return "", ErrBadPath
	}
	return abs, nil
}

// List returns directory entries.
func (s *Service) List(p auth.Principal, rootID, rel string) ([]Entry, error) {
	abs, _, err := s.Resolve(p, rootID, rel)
	if err != nil {
		return nil, err
	}
	des, err := os.ReadDir(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	out := make([]Entry, 0, len(des))
	for _, de := range des {
		info, err := de.Info()
		if err != nil {
			continue
		}
		e := Entry{Name: de.Name(), IsDir: de.IsDir(), Size: info.Size(), ModTime: info.ModTime().Unix(), Mode: info.Mode().Perm().String()}
		if info.Mode()&os.ModeSymlink != 0 {
			e.Link = true
			if st, err := os.Stat(filepath.Join(abs, de.Name())); err == nil {
				e.IsDir = st.IsDir()
				e.Size = st.Size()
			}
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (s *Service) writable(p auth.Principal, rootID, rel string) (string, error) {
	abs, r, err := s.Resolve(p, rootID, rel)
	if err != nil {
		return "", err
	}
	if !r.Writable {
		return "", ErrForbidden
	}
	return abs, nil
}

func chownFor(p auth.Principal, path string) {
	if p.Local || p.UID <= 0 {
		return
	}
	_ = os.Lchown(path, p.UID, -1)
}

// Mkdir creates a directory.
func (s *Service) Mkdir(p auth.Principal, rootID, rel string) error {
	abs, err := s.writable(p, rootID, rel)
	if err != nil {
		return err
	}
	if err := os.Mkdir(abs, 0o2770); err != nil {
		return err
	}
	chownFor(p, abs)
	return nil
}

// Rename moves an entry within the same root.
func (s *Service) Rename(p auth.Principal, rootID, from, to string) error {
	src, err := s.writable(p, rootID, from)
	if err != nil {
		return err
	}
	dst, err := s.writable(p, rootID, to)
	if err != nil {
		return err
	}
	if _, r, _ := s.Resolve(p, rootID, ""); src == r.Path || dst == r.Path {
		return ErrBadPath
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("%s already exists", filepath.Base(dst))
	}
	return os.Rename(src, dst)
}

// Delete removes a file or directory tree.
func (s *Service) Delete(p auth.Principal, rootID, rel string) error {
	abs, err := s.writable(p, rootID, rel)
	if err != nil {
		return err
	}
	if _, r, _ := s.Resolve(p, rootID, ""); abs == r.Path {
		return ErrBadPath
	}
	return os.RemoveAll(abs)
}

// Upload stores a file from r at rel/name, replacing an existing file.
func (s *Service) Upload(p auth.Principal, rootID, rel, name string, r io.Reader) (int64, error) {
	name = filepath.Base(name)
	if name == "." || name == "/" || name == "" {
		return 0, ErrBadPath
	}
	abs, err := s.writable(p, rootID, filepath.Join(rel, name))
	if err != nil {
		return 0, err
	}
	dir := filepath.Dir(abs)
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(tmp, r)
	tmp.Close()
	if err != nil {
		os.Remove(tmp.Name())
		return 0, err
	}
	_ = os.Chmod(tmp.Name(), 0o660)
	chownFor(p, tmp.Name())
	if err := os.Rename(tmp.Name(), abs); err != nil {
		os.Remove(tmp.Name())
		return 0, err
	}
	return n, nil
}

// Open returns a file for download.
func (s *Service) Open(p auth.Principal, rootID, rel string) (*os.File, os.FileInfo, error) {
	abs, _, err := s.Resolve(p, rootID, rel)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, st, nil
}

// Zip streams a directory as a zip archive.
func (s *Service) Zip(p auth.Principal, rootID, rel string, w io.Writer) error {
	abs, _, err := s.Resolve(p, rootID, rel)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(w)
	defer zw.Close()
	base := filepath.Base(abs)
	return filepath.Walk(abs, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // skip unreadable
		}
		relp, _ := filepath.Rel(abs, path)
		name := filepath.ToSlash(filepath.Join(base, relp))
		if info.IsDir() {
			if relp == "." {
				return nil
			}
			_, err := zw.Create(name + "/")
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		hdr.Name = name
		hdr.Method = zip.Deflate
		hdr.Modified = info.ModTime()
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		_, err = io.Copy(fw, f)
		return err
	})
}

// Stat returns info for a path.
func (s *Service) Stat(p auth.Principal, rootID, rel string) (os.FileInfo, error) {
	abs, _, err := s.Resolve(p, rootID, rel)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return st, nil
}

// Now is exposed for tests.
var Now = time.Now
