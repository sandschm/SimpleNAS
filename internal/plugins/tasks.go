package plugins

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"simplenas/internal/version"
	"simplenas/pkg/pluginapi"
)

// MaxDownloadBytes bounds plugin package downloads and uploads.
const MaxDownloadBytes = 200 << 20

// Task is an asynchronous installation.
type Task struct {
	ID       string    `json:"id"`
	Phase    string    `json:"phase"` // downloading | verifying | extracting | installing | done | failed
	Message  string    `json:"message,omitempty"`
	OK       *bool     `json:"ok"`
	PluginID string    `json:"plugin_id,omitempty"`
	Started  time.Time `json:"started"`
	Updated  time.Time `json:"updated"`
}

type taskList struct {
	mu    sync.Mutex
	tasks map[string]*Task
}

func newTaskList() *taskList { return &taskList{tasks: map[string]*Task{}} }

func (t *taskList) create(pluginID string) *Task {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	now := time.Now()
	task := &Task{ID: hex.EncodeToString(b), Phase: "downloading", PluginID: pluginID, Started: now, Updated: now}
	t.mu.Lock()
	t.tasks[task.ID] = task
	// forget finished tasks older than an hour
	for id, old := range t.tasks {
		if old.OK != nil && now.Sub(old.Updated) > time.Hour {
			delete(t.tasks, id)
		}
	}
	t.mu.Unlock()
	return task
}

func (t *taskList) update(id, phase, msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if task, ok := t.tasks[id]; ok {
		task.Phase, task.Message, task.Updated = phase, msg, time.Now()
	}
}

func (t *taskList) setPlugin(id, pluginID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if task, ok := t.tasks[id]; ok {
		task.PluginID = pluginID
	}
}

func (t *taskList) finish(id string, ok bool, msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if task, ok2 := t.tasks[id]; ok2 {
		task.OK = &ok
		task.Message = msg
		task.Updated = time.Now()
		if ok {
			task.Phase = "done"
		} else {
			task.Phase = "failed"
		}
	}
}

func (t *taskList) get(id string) (Task, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	task, ok := t.tasks[id]
	if !ok {
		return Task{}, false
	}
	return *task, true
}

// Task returns a snapshot of an installation task.
func (m *Manager) Task(id string) (Task, bool) { return m.tasks.get(id) }

func (m *Manager) downloadDir() string { return filepath.Join(m.paths.LibDir, ".downloads") }

// download fetches url into the download directory (size-limited).
func (m *Manager) download(ctx context.Context, url string) (string, error) {
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		return "", fmt.Errorf("%w: url must be http(s)", ErrBadPackage)
	}
	if err := os.MkdirAll(m.downloadDir(), 0o700); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := m.httpc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: status %d", url, resp.StatusCode)
	}
	f, err := os.CreateTemp(m.downloadDir(), "pkg-*.tar.gz")
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, MaxDownloadBytes+1))
	f.Close()
	if err != nil {
		_ = os.Remove(f.Name())
		return "", err
	}
	if n > MaxDownloadBytes {
		_ = os.Remove(f.Name())
		return "", fmt.Errorf("%w: download exceeds %d MB", ErrBadPackage, MaxDownloadBytes>>20)
	}
	return f.Name(), nil
}

// InstallFromURL downloads and installs a package asynchronously.
func (m *Manager) InstallFromURL(url, sha256, source, pluginHint string) *Task {
	task := m.tasks.create(pluginHint)
	go func() {
		ctx := context.WithoutCancel(m.ctx)
		path, err := m.download(ctx, url)
		if err != nil {
			m.tasks.finish(task.ID, false, err.Error())
			return
		}
		defer os.Remove(path)
		m.runInstallTask(ctx, task.ID, path, sha256, source)
	}()
	return task
}

// InstallUpload installs an already uploaded package file asynchronously
// (the file is removed afterwards).
func (m *Manager) InstallUpload(path, sha256 string) *Task {
	task := m.tasks.create("")
	go func() {
		defer os.Remove(path)
		m.runInstallTask(context.WithoutCancel(m.ctx), task.ID, path, sha256, "upload")
	}()
	return task
}

func (m *Manager) runInstallTask(ctx context.Context, taskID, path, sha256, source string) {
	if sha256 != "" {
		m.tasks.update(taskID, "verifying", "")
		if err := VerifySHA256(path, sha256); err != nil {
			m.tasks.finish(taskID, false, err.Error())
			return
		}
	}
	m.tasks.update(taskID, "extracting", "")
	mf, err := Inspect(path)
	if err != nil {
		m.tasks.finish(taskID, false, err.Error())
		return
	}
	m.tasks.setPlugin(taskID, mf.ID)
	m.tasks.update(taskID, "installing", mf.Name+" "+mf.Version)
	if _, err := m.InstallFromFile(ctx, path, "", source); err != nil {
		m.tasks.finish(taskID, false, err.Error())
		return
	}
	m.tasks.finish(taskID, true, mf.Name+" "+mf.Version+" installed")
}

// ----- catalog

// CatalogAsset is a downloadable package of a catalog entry.
type CatalogAsset struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// CatalogEntry is one plugin in the catalog.
type CatalogEntry struct {
	ID          string                  `json:"id"`
	Name        string                  `json:"name"`
	Version     string                  `json:"version"`
	Description pluginapi.Text          `json:"description,omitempty"`
	Homepage    string                  `json:"homepage,omitempty"`
	Assets      map[string]CatalogAsset `json:"assets"` // "linux-arm64"
	Requires    struct {
		Core     string `json:"core,omitempty"`
		Protocol int    `json:"protocol,omitempty"`
	} `json:"requires,omitempty"`

	// filled by the core
	InstalledVersion string   `json:"installed_version"`
	UpdateAvailable  bool     `json:"update_available"`
	Installable      bool     `json:"installable"`
	Problems         []string `json:"problems"`
}

type catalogDoc struct {
	Plugins []CatalogEntry `json:"plugins"`
}

// CatalogView is what the UI gets.
type CatalogView struct {
	Plugins []CatalogEntry `json:"plugins"`
	Error   *string        `json:"error"`
}

// ErrNoCatalog is returned when no catalog URL is configured.
var ErrNoCatalog = errors.New("no plugin catalog configured")

func (m *Manager) fetchCatalog(ctx context.Context) ([]CatalogEntry, error) {
	if m.catalogURL == "" {
		return nil, ErrNoCatalog
	}
	if !strings.HasPrefix(m.catalogURL, "https://") && !strings.HasPrefix(m.catalogURL, "http://127.0.0.1") && !strings.HasPrefix(m.catalogURL, "http://localhost") {
		return nil, fmt.Errorf("catalog url must use https")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.catalogURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := m.httpc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalog: status %d", resp.StatusCode)
	}
	var doc catalogDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&doc); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	var out []CatalogEntry
	for _, e := range doc.Plugins {
		if pluginapi.ValidID(e.ID) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Catalog fetches the catalog and annotates it with the installation state.
func (m *Manager) Catalog(ctx context.Context) CatalogView {
	entries, err := m.fetchCatalog(ctx)
	view := CatalogView{Plugins: []CatalogEntry{}}
	if err != nil {
		msg := err.Error()
		view.Error = &msg
		return view
	}
	recs, _ := m.store.Records()
	cur, _ := version.Parse(m.coreVersion)
	for _, e := range entries {
		e.Problems = []string{}
		if rec, ok := recs[e.ID]; ok {
			e.InstalledVersion = rec.Version
			if a, err1 := version.Parse(e.Version); err1 == nil {
				if b, err2 := version.Parse(rec.Version); err2 == nil && version.Less(b, a) {
					e.UpdateAvailable = true
				}
			}
		}
		if _, ok := e.Assets["linux-"+m.arch]; !ok {
			e.Problems = append(e.Problems, "no package for linux-"+m.arch)
		}
		if e.Requires.Protocol != 0 && e.Requires.Protocol != pluginapi.Protocol {
			e.Problems = append(e.Problems, fmt.Sprintf("needs protocol %d, core speaks %d", e.Requires.Protocol, pluginapi.Protocol))
		}
		if e.Requires.Core != "" {
			if c, err := version.ParseConstraint(e.Requires.Core); err == nil && !c.Satisfies(cur) {
				e.Problems = append(e.Problems, fmt.Sprintf("needs core %s", e.Requires.Core))
			}
		}
		e.Installable = len(e.Problems) == 0
		view.Plugins = append(view.Plugins, e)
	}
	return view
}

// InstallFromCatalog starts installing a catalog entry.
func (m *Manager) InstallFromCatalog(ctx context.Context, id string) (*Task, error) {
	entries, err := m.fetchCatalog(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.ID != id {
			continue
		}
		asset, ok := e.Assets["linux-"+m.arch]
		if !ok {
			return nil, fmt.Errorf("%w: catalog has no package for linux-%s", ErrRequirements, m.arch)
		}
		if asset.SHA256 == "" {
			return nil, fmt.Errorf("%w: catalog entry lacks a sha256", ErrBadPackage)
		}
		return m.InstallFromURL(asset.URL, asset.SHA256, "catalog", id), nil
	}
	return nil, fmt.Errorf("%w: %s is not in the catalog", ErrNotFound, id)
}

// CatalogConfigured reports whether a catalog URL is set.
func (m *Manager) CatalogConfigured() bool { return m.catalogURL != "" }
