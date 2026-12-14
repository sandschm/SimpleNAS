package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"simplenas/internal/scheduler"
	"simplenas/internal/version"
	"simplenas/pkg/pluginapi"
)

// Errors of the manager.
var (
	ErrNotFound      = errors.New("plugin not installed")
	ErrNotRunning    = errors.New("plugin is not running")
	ErrRequirements  = errors.New("requirements not met")
	ErrInvalidValues = pluginapi.ErrInvalidValue
	ErrBusy          = errors.New("plugin is busy")
)

// JobRegistry is the part of the scheduler the manager needs.
type JobRegistry interface {
	Register(k scheduler.Kind, h scheduler.Handler)
	Unregister(prefix string)
	List() ([]*scheduler.Schedule, error)
	Create(spec scheduler.Spec) (*scheduler.Schedule, error)
	Delete(id string) error
	DeleteByKindPrefix(prefix string) (int, error)
}

// ShareRecord is a share with the options of every plugin.
type ShareRecord struct {
	Info    pluginapi.ShareInfo
	Plugins map[string]map[string]any
}

// HostServices is what the core offers plugins through the core API; the
// server wires real implementations, tests use fakes.
type HostServices interface {
	Shares(ctx context.Context) ([]ShareRecord, error)
	Mounts(ctx context.Context) ([]pluginapi.MountInfo, error)
	ApplyShares(ctx context.Context) error
	InstallPackages(ctx context.Context, pkgs []string) (installed, already []string, err error)
	RemovePackages(ctx context.Context, pkgs []string) error
	Systemctl(ctx context.Context, action string, unit string) error
	UnitDir() string
}

// Options configure a Manager.
type Options struct {
	Paths       Paths
	Store       *Store
	Launcher    Launcher
	Clock       Clock
	Log         *slog.Logger
	CoreVersion string
	Arch        string // runtime.GOARCH when empty
	Locale      string
	MemoryMB    func() int                        // total RAM; nil = unknown (requirement passes)
	LookPath    func(file string) (string, error) // exec.LookPath when nil
	Jobs        JobRegistry                       // nil: no scheduler integration
	Host        HostServices                      // nil: core API refuses host calls
	HTTPClient  *http.Client                      // downloads (catalog, URLs)
	Catalog     string                            // catalog URL, optional
	OnShares    func(ctx context.Context) error   // re-render shares after option changes (nil ok)
}

// Manager owns all plugin instances.
type Manager struct {
	paths       Paths
	store       *Store
	launcher    Launcher
	clock       Clock
	log         *slog.Logger
	coreVersion string
	arch        string
	locale      string
	memoryMB    func() int
	lookPath    func(string) (string, error)
	startWait   time.Duration // how long enable/update wait for a plugin to run
	jobs        JobRegistry
	host        HostServices
	httpc       *http.Client
	catalogURL  string
	onShares    func(ctx context.Context) error

	mu     sync.Mutex
	ctx    context.Context // daemon lifetime, set by Start
	insts  map[string]*instance
	tokens map[string]string // token -> plugin id
	tasks  *taskList
	busy   map[string]bool // plugins with a lifecycle operation in flight
}

// New creates a manager. Call Start to launch enabled plugins.
func New(o Options) *Manager {
	if o.Clock == nil {
		o.Clock = realClock{}
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Arch == "" {
		o.Arch = runtime.GOARCH
	}
	if o.Launcher == nil {
		o.Launcher = ExecLauncher{}
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: 10 * time.Minute}
	}
	if o.Locale == "" {
		o.Locale = "de"
	}
	return &Manager{
		paths: o.Paths, store: o.Store, launcher: o.Launcher, clock: o.Clock, log: o.Log,
		coreVersion: o.CoreVersion, arch: o.Arch, locale: o.Locale, memoryMB: o.MemoryMB, lookPath: o.LookPath,
		startWait: handshakeTimeout + 5*time.Second,
		jobs:      o.Jobs, host: o.Host, httpc: o.HTTPClient, catalogURL: o.Catalog, onShares: o.OnShares,
		ctx: context.Background(), insts: map[string]*instance{}, tokens: map[string]string{}, tasks: newTaskList(), busy: map[string]bool{},
	}
}

// Start loads the records, creates instances and launches the enabled
// plugins. ctx bounds the daemon lifetime: when it ends, all plugins are
// stopped. Start returns immediately.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	m.ctx = ctx
	m.mu.Unlock()
	recs, err := m.store.Records()
	if err != nil {
		return err
	}
	for id, rec := range recs {
		in, err := m.loadInstance(id)
		if err != nil {
			m.log.Warn("plugin package unreadable", "plugin", id, "err", err)
			continue
		}
		if rec.Enabled {
			m.launch(in)
		}
	}
	return nil
}

// Stop terminates all plugins and waits for them.
func (m *Manager) Stop() {
	m.mu.Lock()
	list := make([]*instance, 0, len(m.insts))
	for _, in := range m.insts {
		list = append(list, in)
	}
	m.mu.Unlock()
	for _, in := range list {
		m.stopInstance(in)
	}
}

// loadInstance reads the installed manifest and registers the instance.
func (m *Manager) loadInstance(id string) (*instance, error) {
	mf, err := ReadInstalledManifest(m.paths.PluginDir(id))
	if err != nil {
		return nil, err
	}
	sink := func(line string) { m.log.Debug("plugin output", "plugin", id, "line", line) }
	in := newInstance(id, mf, sink)
	m.mu.Lock()
	if old, ok := m.insts[id]; ok {
		in.log = old.log
	}
	m.insts[id] = in
	m.mu.Unlock()
	return in, nil
}

func (m *Manager) get(id string) (*instance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in, ok := m.insts[id]
	return in, ok
}

func (m *Manager) record(id string) (*Record, error) {
	recs, err := m.store.Records()
	if err != nil {
		return nil, err
	}
	return recs[id], nil
}

func (m *Manager) registerToken(id, token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for t, pid := range m.tokens {
		if pid == id {
			delete(m.tokens, t)
		}
	}
	m.tokens[token] = id
}

func (m *Manager) unregisterToken(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for t, pid := range m.tokens {
		if pid == id {
			delete(m.tokens, t)
		}
	}
}

// pluginByToken resolves a core API bearer token.
func (m *Manager) pluginByToken(token string) (*instance, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.tokens[token]
	if !ok {
		return nil, false
	}
	in, ok := m.insts[id]
	return in, ok
}

// launch starts the supervise loop of an instance (idempotent while running).
func (m *Manager) launch(in *instance) {
	in.mu.Lock()
	if in.cancel != nil {
		in.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	in.cancel = cancel
	in.done = make(chan struct{})
	in.state, in.message = StateStarting, "" // before the goroutine runs, so waiters never see a stale "stopped"
	in.mu.Unlock()
	m.registerJobs(in)
	go m.supervise(ctx, in)
}

// stopInstance ends the supervise loop and waits for the process to go.
func (m *Manager) stopInstance(in *instance) {
	in.mu.Lock()
	cancel, done := in.cancel, in.done
	in.cancel = nil
	in.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	m.unregisterJobs(in)
	_ = os.Remove(m.paths.Socket(in.id))
	in.setState(StateStopped, "")
}

// waitRunning blocks until the instance runs, fails, or the start wait
// passes. A plugin whose handshake succeeded and whose install hook is
// still at work when the wait is over counts as started: the hook may take
// minutes (packages, downloads) under its own time limit, and its outcome
// shows in the plugin's state. Treating a slow hook as a failed start would
// roll an update back in the middle of the new version's setup.
func (m *Manager) waitRunning(in *instance) error {
	deadline := time.Now().Add(m.startWait)
	for {
		s, msg, _ := in.snapshot()
		switch s {
		case StateRunning:
			return nil
		case StateError, StateIncompatible, StateStopped:
			return fmt.Errorf("%w: %s (%s)", ErrNotRunning, s, msg)
		}
		if time.Now().After(deadline) {
			if s == StateStarting && msg == installingState {
				return nil
			}
			return fmt.Errorf("%w: still %s (%s)", ErrNotRunning, s, msg)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (m *Manager) setBusy(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy[id] {
		return ErrBusy
	}
	m.busy[id] = true
	return nil
}

func (m *Manager) clearBusy(id string) {
	m.mu.Lock()
	delete(m.busy, id)
	m.mu.Unlock()
}

// ----- lifecycle operations

// Enable marks the plugin enabled and starts it.
func (m *Manager) Enable(ctx context.Context, id string) error {
	in, ok := m.get(id)
	if !ok {
		return ErrNotFound
	}
	if err := m.setBusy(id); err != nil {
		return err
	}
	defer m.clearBusy(id)
	if problems := m.requirementProblems(in.manifest); len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrRequirements, strings.Join(problems, "; "))
	}
	if err := m.store.Update(id, func(r *Record) *Record {
		if r != nil {
			r.Enabled = true
			r.UpdatedAt = m.clock.Now()
		}
		return r
	}); err != nil {
		return err
	}
	// a crashed-out instance restarts from scratch
	m.stopInstance(in)
	in.mu.Lock()
	in.crashes = nil
	in.mu.Unlock()
	m.launch(in)
	err := m.waitRunning(in)
	m.sharesDirty(in)
	return err
}

// Disable stops the plugin and marks it disabled.
func (m *Manager) Disable(ctx context.Context, id string) error {
	in, ok := m.get(id)
	if !ok {
		return ErrNotFound
	}
	if err := m.setBusy(id); err != nil {
		return err
	}
	defer m.clearBusy(id)
	if err := m.store.Update(id, func(r *Record) *Record {
		if r != nil {
			r.Enabled = false
			r.UpdatedAt = m.clock.Now()
		}
		return r
	}); err != nil {
		return err
	}
	m.stopInstance(in)
	m.sharesDirty(in)
	return nil
}

// Restart stops and starts a running (enabled) plugin.
func (m *Manager) Restart(ctx context.Context, id string) error {
	in, ok := m.get(id)
	if !ok {
		return ErrNotFound
	}
	rec, err := m.record(id)
	if err != nil {
		return err
	}
	if rec == nil || !rec.Enabled {
		return fmt.Errorf("%w: plugin is disabled", ErrNotRunning)
	}
	if err := m.setBusy(id); err != nil {
		return err
	}
	defer m.clearBusy(id)
	m.stopInstance(in)
	in.mu.Lock()
	in.crashes = nil
	in.mu.Unlock()
	m.launch(in)
	return m.waitRunning(in)
}

// InstallFromFile installs or updates a plugin from a package on disk.
// sha256 is verified when given. The plugin is left disabled on first
// installation and restarted when it was enabled before (update).
func (m *Manager) InstallFromFile(ctx context.Context, tarGz, sha256, source string) (*pluginapi.Manifest, error) {
	if sha256 != "" {
		if err := VerifySHA256(tarGz, sha256); err != nil {
			return nil, err
		}
	}
	mf, err := Inspect(tarGz)
	if err != nil {
		return nil, err
	}
	if problems := m.requirementProblems(mf); len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrRequirements, strings.Join(problems, "; "))
	}
	if err := m.setBusy(mf.ID); err != nil {
		return nil, err
	}
	defer m.clearBusy(mf.ID)
	if err := os.MkdirAll(m.paths.LibDir, 0o755); err != nil {
		return nil, err
	}
	newDir, mf, err := Extract(tarGz, m.paths.LibDir)
	if err != nil {
		return nil, err
	}
	dir := m.paths.PluginDir(mf.ID)
	prev := dir + ".prev"
	old, _ := m.get(mf.ID)
	rec, _ := m.record(mf.ID)
	wasEnabled := rec != nil && rec.Enabled
	if old != nil {
		m.stopInstance(old)
	}
	_ = os.RemoveAll(prev)
	if _, err := os.Stat(dir); err == nil {
		if err := os.Rename(dir, prev); err != nil {
			_ = os.RemoveAll(newDir)
			return nil, err
		}
	}
	if err := os.Rename(newDir, dir); err != nil {
		_ = os.Rename(prev, dir)
		return nil, err
	}
	now := m.clock.Now()
	if err := m.store.Update(mf.ID, func(r *Record) *Record {
		if r == nil {
			return &Record{ID: mf.ID, Version: mf.Version, InstalledAt: now, UpdatedAt: now, Source: source}
		}
		r.Version = mf.Version
		r.UpdatedAt = now
		r.InstalledHook = false // the install hook runs again (idempotent) after an update
		r.Source = source
		return r
	}); err != nil {
		return nil, err
	}
	in, err := m.loadInstance(mf.ID)
	if err != nil {
		return nil, err
	}
	in.log.Add(fmt.Sprintf("core: installed version %s (%s)", mf.Version, source))
	if wasEnabled {
		m.launch(in)
		if err := m.waitRunning(in); err != nil {
			// roll back to the previous package
			m.stopInstance(in)
			in.log.Add("core: new version failed to start, restoring the previous package: " + err.Error())
			if _, statErr := os.Stat(prev); statErr == nil {
				_ = os.RemoveAll(dir)
				_ = os.Rename(prev, dir)
				if restored, lerr := m.loadInstance(mf.ID); lerr == nil {
					_ = m.store.Update(mf.ID, func(r *Record) *Record {
						if r != nil {
							r.Version = restored.manifest.Version
							r.InstalledHook = true
						}
						return r
					})
					m.launch(restored)
				}
			}
			return nil, fmt.Errorf("new version did not start: %w", err)
		}
	}
	m.sharesDirty(in)
	return mf, nil
}

// Uninstall runs the uninstall hook, stops the plugin and removes it.
func (m *Manager) Uninstall(ctx context.Context, id string, purge bool) error {
	in, ok := m.get(id)
	if !ok {
		return ErrNotFound
	}
	if err := m.setBusy(id); err != nil {
		return err
	}
	defer m.clearBusy(id)
	rec, _ := m.record(id)
	// run the hook: start the plugin briefly when it is not running
	if rec != nil && rec.InstalledHook {
		if !in.isRunning() {
			in.mu.Lock()
			in.crashes = nil
			in.mu.Unlock()
			m.launch(in)
			if err := m.waitRunning(in); err != nil {
				in.log.Add("core: could not start the plugin for its uninstall hook: " + err.Error())
			}
		}
		if in.isRunning() {
			if resp, err := in.client.Uninstall(ctx, purge); err != nil {
				in.log.Add("core: uninstall hook failed: " + err.Error())
				m.log.Warn("plugin uninstall hook failed", "plugin", id, "err", err)
			} else {
				for _, l := range splitLines(resp.Log) {
					in.log.Add("uninstall: " + l)
				}
			}
		}
	}
	m.stopInstance(in)
	// schedules and jobs
	if m.jobs != nil {
		m.jobs.Unregister(jobPrefix(id))
		if _, err := m.jobs.DeleteByKindPrefix(jobPrefix(id)); err != nil {
			m.log.Warn("delete plugin schedules", "plugin", id, "err", err)
		}
	}
	// units carrying the plugin marker
	if m.host != nil {
		for _, u := range m.markedUnits(id) {
			_ = m.host.Systemctl(ctx, "disable", u)
			_ = m.host.Systemctl(ctx, "stop", u)
			_ = os.Remove(filepath.Join(m.host.UnitDir(), u))
		}
		_ = m.host.Systemctl(ctx, "daemon-reload", "")
	}
	dir := m.paths.PluginDir(id)
	for _, d := range []string{dir, dir + ".prev", dir + ".new"} {
		_ = os.RemoveAll(d)
	}
	_ = os.Remove(m.paths.Socket(id))
	if purge {
		_ = os.RemoveAll(filepath.Join(m.paths.StateDir, "plugins", id))
		_ = os.RemoveAll(m.paths.SecretsDir(id))
		if rec != nil && len(rec.Packages) > 0 && m.host != nil {
			if err := m.host.RemovePackages(ctx, rec.Packages); err != nil {
				m.log.Warn("remove plugin packages", "plugin", id, "err", err)
			}
		}
	}
	if err := m.store.Update(id, func(*Record) *Record { return nil }); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.insts, id)
	m.mu.Unlock()
	m.sharesDirty(in)
	return nil
}

// markedUnits lists unit files in the unit dir that carry this plugin's marker.
func (m *Manager) markedUnits(id string) []string {
	if m.host == nil {
		return nil
	}
	entries, err := os.ReadDir(m.host.UnitDir())
	if err != nil {
		return nil
	}
	marker := unitMarker(id)
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(m.host.UnitDir(), e.Name()))
		if err != nil {
			continue
		}
		if strings.Contains(string(data), marker) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func unitMarker(id string) string { return "X-SimpleNAS-Plugin=" + id }

// ----- settings

// settingsFor returns stored settings merged over the manifest defaults.
func (m *Manager) settingsFor(in *instance) (map[string]any, error) {
	stored, err := m.store.Settings(in.id)
	if err != nil {
		return pluginapi.Defaults(in.manifest.Settings), err
	}
	out := pluginapi.Defaults(in.manifest.Settings)
	for k, v := range stored {
		out[k] = v
	}
	if vals, err := pluginapi.ValidateValues(in.manifest.Settings, out); err == nil {
		return vals, nil
	}
	return out, nil
}

// Settings returns the settings with secrets masked, plus the schema.
func (m *Manager) Settings(id string) (map[string]any, []pluginapi.Field, error) {
	in, ok := m.get(id)
	if !ok {
		return nil, nil, ErrNotFound
	}
	vals, err := m.settingsFor(in)
	if err != nil {
		return nil, nil, err
	}
	return pluginapi.MaskSecrets(in.manifest.Settings, vals), in.manifest.Settings, nil
}

// UpdateSettings validates, pushes to the running plugin and stores.
func (m *Manager) UpdateSettings(ctx context.Context, id string, incoming map[string]any) (map[string]any, error) {
	in, ok := m.get(id)
	if !ok {
		return nil, ErrNotFound
	}
	stored, _ := m.settingsFor(in)
	merged := pluginapi.MergeSecrets(in.manifest.Settings, stored, incoming)
	vals, err := pluginapi.ValidateValues(in.manifest.Settings, merged)
	if err != nil {
		return nil, err
	}
	if in.isRunning() {
		if err := in.client.PutSettings(ctx, vals); err != nil {
			var pe *ProtocolError
			if errors.As(err, &pe) && pe.Status == http.StatusBadRequest {
				return nil, &pluginapi.FieldError{Field: pe.Body.Field, Msg: pe.Body.Error}
			}
			return nil, fmt.Errorf("plugin did not accept the settings: %w", err)
		}
	}
	if err := m.store.SaveSettings(id, vals); err != nil {
		return nil, err
	}
	// settings may change what the plugin contributes to a share
	if in.isRunning() {
		m.sharesDirty(in)
	}
	return pluginapi.MaskSecrets(in.manifest.Settings, vals), nil
}

// ----- requirements

func (m *Manager) requirementProblems(mf *pluginapi.Manifest) []string {
	var problems []string
	req := mf.Requires
	if req.Core != "" {
		c, err := version.ParseConstraint(req.Core)
		if err != nil {
			problems = append(problems, "invalid core constraint "+req.Core)
		} else if v, err := version.Parse(m.coreVersion); err == nil && !c.Satisfies(v) {
			problems = append(problems, fmt.Sprintf("needs core %s, this is %s", req.Core, m.coreVersion))
		}
	}
	if len(req.Arch) > 0 {
		ok := false
		for _, a := range req.Arch {
			if a == m.arch {
				ok = true
			}
		}
		if !ok {
			problems = append(problems, fmt.Sprintf("built for %s, this host is %s", strings.Join(req.Arch, "/"), m.arch))
		}
	}
	if req.MinMemoryMB > 0 && m.memoryMB != nil {
		if have := m.memoryMB(); have > 0 && have < req.MinMemoryMB {
			problems = append(problems, fmt.Sprintf("needs %d MB RAM, this host has %d MB", req.MinMemoryMB, have))
		}
	}
	for _, c := range req.Commands {
		lp := m.lookPath
		if lp == nil {
			lp = lookPathDefault
		}
		if _, err := lp(c); err != nil {
			problems = append(problems, "command not found: "+c)
		}
	}
	return problems
}

// ----- share hooks

// ValidateShareOptions coerces the options of enabled plugins and keeps the
// options of unknown or disabled plugins untouched.
func (m *Manager) ValidateShareOptions(opts map[string]map[string]any) (map[string]map[string]any, error) {
	if len(opts) == 0 {
		return nil, nil
	}
	out := make(map[string]map[string]any, len(opts))
	for id, vals := range opts {
		in, ok := m.get(id)
		if !ok || len(in.manifest.ShareOptions) == 0 {
			if len(vals) > 0 {
				out[id] = vals
			}
			continue
		}
		coerced, err := pluginapi.ValidateValues(in.manifest.ShareOptions, vals)
		if err != nil {
			return nil, fmt.Errorf("plugin %s: %w", id, err)
		}
		out[id] = coerced
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// ShareFragments collects sanitized smb.conf lines from every running plugin
// with share options. Unreachable plugins contribute nothing (fail open).
func (m *Manager) ShareFragments(ctx context.Context, share pluginapi.ShareInfo, opts map[string]map[string]any) []string {
	m.mu.Lock()
	list := make([]*instance, 0, len(m.insts))
	for _, in := range m.insts {
		list = append(list, in)
	}
	m.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].id < list[j].id })
	var out []string
	for _, in := range list {
		if len(in.manifest.ShareOptions) == 0 || !in.isRunning() {
			continue
		}
		vals := pluginapi.Defaults(in.manifest.ShareOptions)
		for k, v := range opts[in.id] {
			vals[k] = v
		}
		share.Options = vals
		lines, err := in.client.ShareConfig(ctx, share, vals)
		if err != nil {
			m.log.Warn("share-config hook failed", "plugin", in.id, "share", share.Name, "err", err)
			in.log.Add("core: share-config hook failed for " + share.Name + ": " + err.Error())
			continue
		}
		ok, rejected := SanitizeSMB(lines)
		for _, r := range rejected {
			in.log.Add("core: rejected smb.conf line for " + share.Name + ": " + r)
		}
		if len(ok) > 0 {
			out = append(out, "# plugin "+in.id)
			out = append(out, ok...)
		}
	}
	return out
}

// HasShareOptions reports whether any enabled plugin declares share options.
func (m *Manager) HasShareOptions() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, in := range m.insts {
		if len(in.manifest.ShareOptions) > 0 && in.isRunning() {
			return true
		}
	}
	return false
}

// sharesDirty re-renders shares when the plugin participates in them.
func (m *Manager) sharesDirty(in *instance) {
	if m.onShares == nil || len(in.manifest.ShareOptions) == 0 {
		return
	}
	go func() {
		if err := m.onShares(context.WithoutCancel(m.ctx)); err != nil {
			m.log.Warn("re-render shares after plugin change", "plugin", in.id, "err", err)
		}
	}()
}

// ----- events

// Emit delivers an event to every running plugin subscribed to its type.
func (m *Manager) Emit(ev pluginapi.Event) {
	m.mu.Lock()
	list := make([]*instance, 0, len(m.insts))
	for _, in := range m.insts {
		list = append(list, in)
	}
	m.mu.Unlock()
	for _, in := range list {
		subscribed := false
		for _, t := range in.manifest.Events {
			if t == ev.Type {
				subscribed = true
			}
		}
		if !subscribed || !in.isRunning() {
			continue
		}
		go func(in *instance) {
			if err := in.client.Event(context.WithoutCancel(m.ctx), ev); err != nil {
				in.log.Add("core: event " + ev.Type + " failed: " + err.Error())
			}
		}(in)
	}
}

// ----- scheduler integration

func jobPrefix(id string) string { return "plugin." + id + "." }

func toParamSpecs(fields []pluginapi.Field) []scheduler.ParamSpec {
	out := make([]scheduler.ParamSpec, 0, len(fields))
	for _, f := range fields {
		p := scheduler.ParamSpec{Key: f.Key, Type: scheduler.ParamType(f.Type), Label: f.Label, Help: f.Help, Required: f.Required, Default: f.Default, Min: f.Min, Max: f.Max}
		for _, o := range f.Options {
			p.Options = append(p.Options, scheduler.Option{Value: o.Value, Label: o.Label})
		}
		out = append(out, p)
	}
	return out
}

func (m *Manager) registerJobs(in *instance) {
	if m.jobs == nil {
		return
	}
	for _, j := range in.manifest.Jobs {
		kind := jobPrefix(in.id) + j.Kind
		local := j.Kind
		m.jobs.Register(scheduler.Kind{
			Kind: kind, Label: j.Label, Description: j.Description, Params: toParamSpecs(j.Params), Source: "plugin:" + in.id,
		}, func(ctx context.Context, params json.RawMessage, log func(string)) (string, error) {
			if !in.isRunning() {
				return "", fmt.Errorf("plugin %s is not running", in.id)
			}
			var p map[string]any
			if len(params) > 0 {
				if err := json.Unmarshal(params, &p); err != nil {
					return "", fmt.Errorf("invalid params: %w", err)
				}
			}
			resp, err := in.client.RunJob(ctx, pluginapi.JobRunRequest{Kind: local, Params: p, RunID: runIDFrom(ctx)})
			if err != nil {
				return "", err
			}
			for _, l := range splitLines(resp.Log) {
				log(l)
			}
			if !resp.OK {
				return resp.Message, errors.New("job reported failure")
			}
			return resp.Message, nil
		})
	}
}

func (m *Manager) unregisterJobs(in *instance) {
	if m.jobs == nil {
		return
	}
	m.jobs.Unregister(jobPrefix(in.id))
}

type runIDKey struct{}

// WithRunID attaches a scheduler run id for the plugin to see.
func WithRunID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, runIDKey{}, id)
}

func runIDFrom(ctx context.Context) string {
	s, _ := ctx.Value(runIDKey{}).(string)
	return s
}
