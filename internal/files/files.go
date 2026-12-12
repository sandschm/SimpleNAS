// Package files implements the web file manager on top of shares and
// home directories. All filesystem access goes through os.Root so that
// symlinks can never lead outside the selected root, even if they are
// swapped between check and use.
package files

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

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
		if st, err := os.Stat(p.Home); err == nil && st.IsDir() {
			roots = append(roots, Root{ID: "home", Name: "Home (" + p.Username + ")", Path: p.Home, Writable: true, Kind: "home"})
		}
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

// cleanRel normalises a user supplied relative path: ".." components can
// never climb above the root (they are clamped), absolute paths are made
// relative, and the result uses forward slashes.
func cleanRel(rel string) string {
	rel = strings.ReplaceAll(rel, "\\", "/")
	c := path.Clean("/" + rel)
	return strings.TrimPrefix(c, "/")
}

// open returns an os.Root for the given root id plus the cleaned relative
// path. The caller must Close the root.
func (s *Service) open(p auth.Principal, rootID, rel string, write bool) (*os.Root, Root, string, error) {
	r, err := s.root(p, rootID)
	if err != nil {
		return nil, r, "", err
	}
	if write && !r.Writable {
		return nil, r, "", ErrForbidden
	}
	root, err := os.OpenRoot(r.Path)
	if err != nil {
		return nil, r, "", mapErr(err)
	}
	return root, r, cleanRel(rel), nil
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return ErrNotFound
	case errors.Is(err, fs.ErrPermission):
		return ErrForbidden
	}
	var pe *os.PathError
	if errors.As(err, &pe) && strings.Contains(pe.Err.Error(), "escapes from parent") {
		return ErrBadPath
	}
	return err
}

func chownFor(root *os.Root, p auth.Principal, rel string) {
	if p.Local || p.UID <= 0 {
		return
	}
	_ = root.Lchown(rel, p.UID, -1)
}

// List returns directory entries.
func (s *Service) List(p auth.Principal, rootID, rel string) ([]Entry, error) {
	root, _, rel, err := s.open(p, rootID, rel, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir := "."
	if rel != "" {
		dir = rel
	}
	des, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return nil, mapErr(err)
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
			// Stat through the root: a link pointing outside is reported as broken.
			if st, err := root.Stat(path.Join(rel, de.Name())); err == nil {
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

// Mkdir creates a directory.
func (s *Service) Mkdir(p auth.Principal, rootID, rel string) error {
	root, _, rel, err := s.open(p, rootID, rel, true)
	if err != nil {
		return err
	}
	defer root.Close()
	if rel == "" {
		return ErrBadPath
	}
	if err := root.Mkdir(rel, 0o770|os.ModeSetgid); err != nil {
		return mapErr(err)
	}
	chownFor(root, p, rel)
	return nil
}

// Rename moves an entry within the same root.
func (s *Service) Rename(p auth.Principal, rootID, from, to string) error {
	root, _, from, err := s.open(p, rootID, from, true)
	if err != nil {
		return err
	}
	defer root.Close()
	to = cleanRel(to)
	if from == "" || to == "" {
		return ErrBadPath
	}
	if _, err := root.Lstat(to); err == nil {
		return fmt.Errorf("%s already exists", path.Base(to))
	}
	return mapErr(root.Rename(from, to))
}

// Delete removes a file or directory tree.
func (s *Service) Delete(p auth.Principal, rootID, rel string) error {
	root, _, rel, err := s.open(p, rootID, rel, true)
	if err != nil {
		return err
	}
	defer root.Close()
	if rel == "" {
		return ErrBadPath
	}
	return mapErr(root.RemoveAll(rel))
}

// Upload stores a file from r at rel/name, replacing an existing file.
func (s *Service) Upload(p auth.Principal, rootID, rel, name string, r io.Reader) (int64, error) {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == "/" || name == "" || name == ".." {
		return 0, ErrBadPath
	}
	root, _, rel, err := s.open(p, rootID, rel, true)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	target := path.Join(rel, name)
	tmpName := path.Join(rel, ".upload-"+name+".part")
	f, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_EXCL, 0o660)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return 0, fmt.Errorf("an upload of %s is already in progress", name)
		}
		return 0, mapErr(err)
	}
	n, err := io.Copy(f, r)
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(tmpName)
		return 0, err
	}
	chownFor(root, p, tmpName)
	if err := root.Rename(tmpName, target); err != nil {
		_ = root.Remove(tmpName)
		return 0, mapErr(err)
	}
	return n, nil
}

// Open returns a file for download. The caller closes both.
func (s *Service) Open(p auth.Principal, rootID, rel string) (*os.File, *os.Root, os.FileInfo, error) {
	root, _, rel, err := s.open(p, rootID, rel, false)
	if err != nil {
		return nil, nil, nil, err
	}
	if rel == "" {
		root.Close()
		return nil, nil, nil, ErrBadPath
	}
	f, err := root.Open(rel)
	if err != nil {
		root.Close()
		return nil, nil, nil, mapErr(err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		root.Close()
		return nil, nil, nil, err
	}
	return f, root, st, nil
}

// Zip streams a directory as a zip archive.
func (s *Service) Zip(p auth.Principal, rootID, rel string, w io.Writer) error {
	root, r, rel, err := s.open(p, rootID, rel, false)
	if err != nil {
		return err
	}
	defer root.Close()
	start := "."
	base := filepath.Base(r.Path)
	if rel != "" {
		start = rel
		base = path.Base(rel)
	}
	zw := zip.NewWriter(w)
	defer zw.Close()
	rfs := root.FS()
	return fs.WalkDir(rfs, start, func(pth string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // skip unreadable entries
		}
		relp := strings.TrimPrefix(strings.TrimPrefix(pth, start), "/")
		name := base
		if relp != "" {
			name = base + "/" + relp
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if pth == start {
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
		f, err := rfs.Open(pth)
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
	root, _, rel, err := s.open(p, rootID, rel, false)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if rel == "" {
		rel = "."
	}
	st, err := root.Stat(rel)
	if err != nil {
		return nil, mapErr(err)
	}
	return st, nil
}
