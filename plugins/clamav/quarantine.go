package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// Sources of a quarantined file or detection.
const (
	sourceScan     = "scan"
	sourceOnAccess = "on-access"
)

// qItem is one quarantined file.
type qItem struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	Name      string    `json:"name"`
	Original  string    `json:"original_path"`
	Signature string    `json:"signature,omitempty"`
	Time      time.Time `json:"time"`
	Size      int64     `json:"size"`
	Share     string    `json:"share,omitempty"`
	Store     string    `json:"store"`

	file string // stored file
	dir  string // item directory
}

// qMeta is meta.json next to a quarantined file.
type qMeta struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	Original  string    `json:"original_path"`
	Signature string    `json:"signature"`
	Time      time.Time `json:"time"`
	Size      int64     `json:"size"`
	Mode      uint32    `json:"mode"`
	UID       int       `json:"uid"`
	GID       int       `json:"gid"`
	ModTime   time.Time `json:"mod_time"`
	Share     string    `json:"share,omitempty"`
}

// quarantine manages the quarantine directories. A file is quarantined by
// a rename, which is instant and needs no extra space but cannot cross
// filesystems: files on the filesystem of the plugin's data directory go
// to the central store, files elsewhere to
// <mount point>/.simplenas-quarantine. Each item is a directory
// <store>/items/<id>/ holding the file as "data" and its meta.json.
type quarantine struct {
	paths    hostPaths
	deviceOf func(path string) (uint64, error) // overridable in tests
}

func newQuarantine(paths hostPaths) *quarantine {
	return &quarantine{paths: paths, deviceOf: deviceOf}
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// StoreFor returns the quarantine directory for a file or directory.
func (q *quarantine) StoreFor(path string) string {
	_ = os.MkdirAll(q.paths.Quarantine, 0o700)
	central, err1 := q.deviceOf(q.paths.Quarantine)
	dev, err2 := q.deviceOf(path)
	if err1 != nil || err2 != nil || central == dev {
		return q.paths.Quarantine
	}
	mi, _ := os.ReadFile(q.paths.MountInfo)
	mp := mountPointOf(mi, path)
	if mp == "/" {
		return q.paths.Quarantine
	}
	return filepath.Join(mp, quarantineDirName)
}

func ensureStore(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// Stores lists every quarantine directory that may hold files: the central
// one and the ones on other filesystems.
func (q *quarantine) Stores(ctx context.Context, p *plugin) []string {
	set := map[string]bool{q.paths.Quarantine: true}
	if shares, err := p.host.Shares(ctx); err == nil {
		for _, s := range shares {
			if _, err := os.Stat(s.Path); err == nil {
				set[q.StoreFor(s.Path)] = true
			}
		}
	}
	if mounts, err := p.host.Mounts(ctx); err == nil {
		for _, m := range mounts {
			if m.Mounted && m.MountPoint != "" && m.MountPoint != "/" {
				set[filepath.Join(m.MountPoint, quarantineDirName)] = true
			}
		}
	}
	var out []string
	for s := range set {
		if st, err := os.Stat(s); err == nil && st.IsDir() {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Add moves an infected file into quarantine. source says who found it
// (a scan or on-access protection).
func (q *quarantine) Add(path, signature, share, source string) (*qItem, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	store := q.StoreFor(path)
	if err := ensureStore(store); err != nil {
		return nil, err
	}
	id := newID()
	dir := filepath.Join(store, "items", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	meta := qMeta{ID: id, Source: source, Original: path, Signature: signature, Time: time.Now(), Size: st.Size(), Mode: uint32(st.Mode().Perm()), ModTime: st.ModTime(), Share: share}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		meta.UID, meta.GID = int(sys.Uid), int(sys.Gid)
	}
	data, _ := json.MarshalIndent(meta, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), data, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	dst := filepath.Join(dir, "data")
	if err := moveFile(path, dst); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	_ = os.Chmod(dst, 0o600)
	return &qItem{ID: id, Source: source, Name: filepath.Base(path), Original: path, Signature: signature, Time: meta.Time, Size: meta.Size, Share: share, Store: store, file: dst, dir: dir}, nil
}

// moveFile renames src to dst and falls back to copy and delete when the
// two are on different filesystems.
func moveFile(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || !errors.Is(err, syscall.EXDEV) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return os.Remove(src)
}

// List returns the quarantined files of all stores, newest first.
func (q *quarantine) List(stores []string) []qItem {
	var items []qItem
	for _, store := range stores {
		entries, _ := os.ReadDir(filepath.Join(store, "items"))
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(store, "items", e.Name())
			data, err := os.ReadFile(filepath.Join(dir, "meta.json"))
			if err != nil {
				continue
			}
			var m qMeta
			if json.Unmarshal(data, &m) != nil || m.ID != e.Name() {
				continue
			}
			file := filepath.Join(dir, "data")
			if _, err := os.Lstat(file); err != nil {
				continue
			}
			if m.Source == "" {
				m.Source = sourceScan
			}
			items = append(items, qItem{ID: m.ID, Source: m.Source, Name: filepath.Base(m.Original), Original: m.Original, Signature: m.Signature, Time: m.Time, Size: m.Size, Share: m.Share, Store: store, file: file, dir: dir})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Time.After(items[j].Time) })
	return items
}

// Find returns the item with the given id.
func (q *quarantine) Find(stores []string, id string) (*qItem, error) {
	for _, it := range q.List(stores) {
		if it.ID == id {
			cp := it
			return &cp, nil
		}
	}
	return nil, errNotFound
}

// errConflict marks a restore whose target exists.
var errConflict = errors.New("target exists")

// Restore moves a quarantined file back to where it came from, with its
// owner, mode and modification time.
func (q *quarantine) Restore(it *qItem) error {
	if st, err := os.Stat(filepath.Dir(it.Original)); err != nil || !st.IsDir() {
		return fmt.Errorf("the folder %s no longer exists", filepath.Dir(it.Original))
	}
	if _, err := os.Lstat(it.Original); err == nil {
		return errConflict
	}
	var m qMeta
	if data, err := os.ReadFile(filepath.Join(it.dir, "meta.json")); err == nil {
		_ = json.Unmarshal(data, &m)
	}
	if err := moveFile(it.file, it.Original); err != nil {
		return err
	}
	if m.ID != "" {
		_ = os.Chown(it.Original, m.UID, m.GID)
		_ = os.Chmod(it.Original, os.FileMode(m.Mode))
		if !m.ModTime.IsZero() {
			_ = os.Chtimes(it.Original, time.Now(), m.ModTime)
		}
	}
	return os.RemoveAll(it.dir)
}

// Delete removes a quarantined file for good.
func (q *quarantine) Delete(it *qItem) error { return os.RemoveAll(it.dir) }
