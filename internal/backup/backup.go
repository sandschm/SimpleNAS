// Package backup creates, lists, restores and prunes archives of the
// SimpleNAS configuration (/etc/simplenas), the core state
// (/var/lib/simplenas) and an LDAP dump. See docs/architecture.md 5.6.
//
// Archive layout (paths are always relative and independent of the actual
// directories, so a backup from a Pi restores into temporary roots in tests):
//
//	meta.json
//	etc/simplenas/**                         everything except plugins/<id>/data
//	var/lib/simplenas/*.json
//	var/lib/simplenas/plugins/<id>/settings.json
//	var/lib/simplenas/local-users/**
//	var/lib/simplenas/runs/**
//	ldap.ldif                                slapcat -n 1, when available
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"simplenas/internal/sysutil"
)

// Archive name prefixes and the name pattern the API accepts.
const (
	Prefix = "simplenas-backup-"
	Suffix = ".tar.gz"
	// EtcPrefix and StatePrefix are the directory names inside an archive.
	EtcPrefix   = "etc/simplenas"
	StatePrefix = "var/lib/simplenas"
	metaName    = "meta.json"
	ldifName    = "ldap.ldif"
	// DefaultKeep is the retention used by prune when nothing is given.
	DefaultKeep = 5
)

// NameRe validates archive names coming from the API or CLI.
var NameRe = regexp.MustCompile(`^simplenas-backup-[A-Za-z0-9._-]+\.tar\.gz$`)

// ErrNotFound reports a missing archive.
var ErrNotFound = errors.New("backup not found")

// ErrBadName reports an archive name that does not match NameRe.
var ErrBadName = errors.New("invalid backup name")

// CommandRunner executes an external command and returns its stdout. The
// daemon passes a wrapper around sysutil.Run; tests pass a fake.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

type sysRunner struct{}

func (sysRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	return sysutil.Run(ctx, name, args...)
}

// DefaultRunner returns a CommandRunner backed by sysutil.Run.
func DefaultRunner() CommandRunner { return sysRunner{} }

// Options configures Create/List/Restore/Prune and the CLI/HTTP front-ends.
type Options struct {
	EtcDir   string // /etc/simplenas
	StateDir string // /var/lib/simplenas
	OutDir   string // default <StateDir>/backups
	Version  string // core version written into the archive name and meta
	Reason   string // free text ("update", "manual", ...)
	Runner   CommandRunner
	Now      func() time.Time
}

func (o Options) outDir() string {
	if o.OutDir != "" {
		return o.OutDir
	}
	return filepath.Join(o.StateDir, "backups")
}

func (o Options) runner() CommandRunner {
	if o.Runner != nil {
		return o.Runner
	}
	return DefaultRunner()
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// Info describes one archive. It is what the API returns.
type Info struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Created  time.Time `json:"created"`
	Version  string    `json:"version"`
	Reason   string    `json:"reason,omitempty"`
	Hostname string    `json:"hostname"`
	HasLDAP  bool      `json:"has_ldap"`
}

// meta is the meta.json document inside an archive.
type meta struct {
	Version  string    `json:"version"`
	Created  time.Time `json:"created"`
	Hostname string    `json:"hostname"`
	Reason   string    `json:"reason,omitempty"`
	HasLDAP  bool      `json:"has_ldap"`
	LDAPNote string    `json:"ldap_note,omitempty"`
}

var unsafeRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// ArchiveName returns the archive file name for a version and time.
func ArchiveName(version string, t time.Time) string {
	v := unsafeRe.ReplaceAllString(strings.TrimSpace(version), "-")
	if v == "" {
		v = "dev"
	}
	return Prefix + v + "-" + t.Format("20060102-150405") + Suffix
}

// Create writes a new archive into o.OutDir and returns its description.
func Create(ctx context.Context, o Options) (*Info, error) {
	if o.EtcDir == "" || o.StateDir == "" {
		return nil, errors.New("backup: EtcDir and StateDir are required")
	}
	outDir := o.outDir()
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, fmt.Errorf("create backup directory: %w", err)
	}
	now := o.now()
	host, _ := os.Hostname()
	m := meta{Version: o.Version, Created: now.UTC().Truncate(time.Second), Hostname: host, Reason: o.Reason}

	// The LDAP dump first: meta.json must say whether it is included and is
	// written as the first entry so that List can stop reading early.
	var ldif []byte
	if out, err := o.runner().Run(ctx, "slapcat", "-n", "1"); err != nil {
		m.LDAPNote = "slapcat failed or is not installed: " + firstLine(err.Error())
	} else if strings.TrimSpace(out) == "" {
		m.LDAPNote = "slapcat returned no entries"
	} else {
		ldif = []byte(out)
		m.HasLDAP = true
	}

	name := ArchiveName(o.Version, now)
	final := filepath.Join(outDir, name)
	tmp, err := os.CreateTemp(outDir, "."+name+".*")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	cleanup := func() { tmp.Close(); os.Remove(tmpName) }
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return nil, err
	}
	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	w := &writer{tw: tw, now: m.Created}

	if err := w.bytes(metaName, mustJSON(m), 0o600); err != nil {
		cleanup()
		return nil, err
	}
	if err := w.tree(o.EtcDir, EtcPrefix, excludeEtc); err != nil {
		cleanup()
		return nil, fmt.Errorf("archive %s: %w", o.EtcDir, err)
	}
	if err := w.tree(o.StateDir, StatePrefix, includeState); err != nil {
		cleanup()
		return nil, fmt.Errorf("archive %s: %w", o.StateDir, err)
	}
	if ldif != nil {
		if err := w.bytes(ldifName, ldif, 0o600); err != nil {
			cleanup()
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		cleanup()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		cleanup()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return nil, err
	}
	if err := os.Rename(tmpName, final); err != nil {
		os.Remove(tmpName)
		return nil, err
	}
	st, err := os.Stat(final)
	if err != nil {
		return nil, err
	}
	return &Info{Name: name, Path: final, Size: st.Size(), Created: m.Created, Version: m.Version, Reason: m.Reason, Hostname: m.Hostname, HasLDAP: m.HasLDAP}, nil
}

// filter decides for a path relative to the tree root (slash separated)
// whether it is archived. Directories are visited when the filter returns
// true or descend; files are archived when it returns true.
type filter func(rel string, isDir bool) (include bool, descend bool)

// excludeEtc archives everything under /etc/simplenas except plugins/<id>/data.
func excludeEtc(rel string, isDir bool) (bool, bool) {
	parts := strings.Split(rel, "/")
	if len(parts) >= 3 && parts[0] == "plugins" && parts[2] == "data" {
		return false, false
	}
	return true, true
}

// includeState archives *.json, plugins/<id>/settings.json, local-users/**
// and runs/** under the state directory; backups/ and update/ are skipped.
func includeState(rel string, isDir bool) (bool, bool) {
	parts := strings.Split(rel, "/")
	switch parts[0] {
	case "backups", "update":
		return false, false
	case "local-users", "runs":
		return true, true
	case "plugins":
		switch len(parts) {
		case 1:
			return false, true // plugins/ itself: descend only
		case 2:
			return isDir, isDir // plugins/<id>/: descend, archive dir entry
		case 3:
			return !isDir && parts[2] == "settings.json", false
		}
		return false, false
	}
	if len(parts) == 1 && !isDir && strings.HasSuffix(parts[0], ".json") {
		return true, false
	}
	return false, false
}

type writer struct {
	tw  *tar.Writer
	now time.Time
}

func (w *writer) bytes(name string, data []byte, mode os.FileMode) error {
	h := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: int64(mode), Size: int64(len(data)), ModTime: w.now, Format: tar.FormatPAX}
	if err := w.tw.WriteHeader(h); err != nil {
		return err
	}
	_, err := w.tw.Write(data)
	return err
}

// tree walks root and archives the entries selected by f under prefix.
// Only directories and regular files are archived; symlinks, sockets and
// devices are skipped. A missing root is not an error.
func (w *writer) tree(root, prefix string, f filter) error {
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		include, descend := f(rel, d.IsDir())
		if d.IsDir() {
			if !descend && !include {
				return filepath.SkipDir
			}
			if !include {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			h := &tar.Header{Typeflag: tar.TypeDir, Name: prefix + "/" + rel + "/", Mode: int64(fi.Mode().Perm()), ModTime: fi.ModTime(), Format: tar.FormatPAX}
			if err := w.tw.WriteHeader(h); err != nil {
				return err
			}
			if !descend {
				return filepath.SkipDir
			}
			return nil
		}
		if !include || !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		fh, err := os.Open(p)
		if err != nil {
			return err
		}
		defer fh.Close()
		h := &tar.Header{Typeflag: tar.TypeReg, Name: prefix + "/" + rel, Mode: int64(fi.Mode().Perm()), Size: fi.Size(), ModTime: fi.ModTime(), Format: tar.FormatPAX}
		if err := w.tw.WriteHeader(h); err != nil {
			return err
		}
		// Copy exactly Size bytes: a file growing during the walk must not
		// corrupt the archive.
		_, err = io.CopyN(w.tw, fh, fi.Size())
		return err
	})
}

func mustJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ")
	return append(b, '\n')
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// List returns the archives in outDir, newest first.
func List(outDir string) ([]Info, error) {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Info{}, nil
		}
		return nil, err
	}
	out := []Info{}
	for _, e := range entries {
		if e.IsDir() || !NameRe.MatchString(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		info := Info{Name: e.Name(), Path: filepath.Join(outDir, e.Name()), Size: fi.Size(), Created: fi.ModTime().UTC()}
		if m, err := readMeta(info.Path); err == nil {
			info.Created, info.Version, info.Reason, info.Hostname, info.HasLDAP = m.Created, m.Version, m.Reason, m.Hostname, m.HasLDAP
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.After(out[j].Created)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// Stat returns the Info of one archive by name.
func Stat(outDir, name string) (*Info, error) {
	if !NameRe.MatchString(name) {
		return nil, ErrBadName
	}
	list, err := List(outDir)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, ErrNotFound
}

// readMeta reads meta.json from an archive, looking at the first entries only.
func readMeta(p string) (*meta, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for i := 0; i < 5; i++ {
		h, err := tr.Next()
		if err != nil {
			return nil, err
		}
		if path.Clean(h.Name) == metaName {
			var m meta
			if err := json.NewDecoder(io.LimitReader(tr, 1<<20)).Decode(&m); err != nil {
				return nil, err
			}
			return &m, nil
		}
	}
	return nil, errors.New("meta.json not found")
}

// Restore extracts an archive into etcDir and stateDir. Entries are mapped
// from the archive's relative layout; anything outside the two prefixes
// (meta.json, ldap.ldif) is not written to disk. With withLDAP the LDAP
// dump is loaded via slapadd into database 1 while slapd is stopped.
func Restore(ctx context.Context, archive, etcDir, stateDir string, withLDAP bool, runner CommandRunner) error {
	if etcDir == "" || stateDir == "" {
		return errors.New("restore: etcDir and stateDir are required")
	}
	if runner == nil {
		runner = DefaultRunner()
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	tr := tar.NewReader(gz)
	var ldif []byte
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("restore: %w", err)
		}
		name, err := safeName(h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir, tar.TypeReg:
		default:
			return fmt.Errorf("restore: unsupported entry type for %q", h.Name)
		}
		if name == metaName {
			continue
		}
		if name == ldifName {
			if withLDAP {
				ldif, err = io.ReadAll(tr)
				if err != nil {
					return err
				}
			}
			continue
		}
		dst := ""
		switch {
		case name == EtcPrefix || strings.HasPrefix(name, EtcPrefix+"/"):
			dst = filepath.Join(etcDir, filepath.FromSlash(strings.TrimPrefix(name, EtcPrefix)))
		case name == StatePrefix || strings.HasPrefix(name, StatePrefix+"/"):
			dst = filepath.Join(stateDir, filepath.FromSlash(strings.TrimPrefix(name, StatePrefix)))
		default:
			return fmt.Errorf("restore: unexpected entry %q", h.Name)
		}
		mode := os.FileMode(h.Mode).Perm()
		if h.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(dst, mode|0o700); err != nil {
				return err
			}
			if err := os.Chmod(dst, mode); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return err
		}
		if err := writeFile(dst, tr, mode); err != nil {
			return fmt.Errorf("restore %s: %w", name, err)
		}
	}
	if withLDAP {
		if ldif == nil {
			return errors.New("restore: archive contains no ldap.ldif")
		}
		return loadLDIF(ctx, runner, ldif)
	}
	return nil
}

// safeName cleans an archive entry name and rejects absolute paths and
// anything that escapes the archive root.
func safeName(name string) (string, error) {
	if strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
		return "", fmt.Errorf("restore: refusing absolute or odd path %q", name)
	}
	// Check the raw components: Clean would silently fold "a/../../x".
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("restore: refusing path traversal in %q", name)
		}
	}
	n := strings.TrimPrefix(path.Clean("/"+name), "/")
	if n == "" || n == "." {
		return "", fmt.Errorf("restore: empty entry name %q", name)
	}
	return n, nil
}

// writeFile streams r into dst atomically with the given mode.
func writeFile(dst string, r io.Reader, mode os.FileMode) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	fail := func(err error) error { tmp.Close(); os.Remove(tmpName); return err }
	if _, err := io.Copy(tmp, r); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, dst)
}

// loadLDIF replaces database 1 of slapd with the dump. slapadd must run while
// slapd is stopped; the files it creates belong to root, so ownership is
// handed back to the openldap user afterwards (errors there are ignored:
// non-Debian layouts differ).
func loadLDIF(ctx context.Context, runner CommandRunner, ldif []byte) error {
	tmp, err := os.CreateTemp("", "simplenas-restore-*.ldif")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(ldif); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_, _ = runner.Run(ctx, "systemctl", "stop", "slapd")
	_, addErr := runner.Run(ctx, "slapadd", "-n", "1", "-l", tmp.Name())
	_, _ = runner.Run(ctx, "chown", "-R", "openldap:openldap", "/var/lib/ldap")
	if _, err := runner.Run(ctx, "systemctl", "start", "slapd"); err != nil && addErr == nil {
		return fmt.Errorf("restore: start slapd: %w", err)
	}
	if addErr != nil {
		return fmt.Errorf("restore: slapadd: %w", addErr)
	}
	return nil
}

// Prune deletes all but the newest keep archives and returns the names it
// removed. keep must be at least 1.
func Prune(outDir string, keep int) ([]string, error) {
	if keep < 1 {
		return nil, errors.New("prune: keep must be at least 1")
	}
	list, err := List(outDir)
	if err != nil {
		return nil, err
	}
	removed := []string{}
	for i := keep; i < len(list); i++ {
		if err := os.Remove(list[i].Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed = append(removed, list[i].Name)
	}
	return removed, nil
}

// Delete removes one archive by name.
func Delete(outDir, name string) error {
	if !NameRe.MatchString(name) {
		return ErrBadName
	}
	err := os.Remove(filepath.Join(outDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// humanSize renders bytes for CLI output and job messages.
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
