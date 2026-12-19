package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"simplenas/internal/scheduler"
	"simplenas/internal/state"
	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// ----- an in-process test plugin served through the SDK

type testPlugin struct {
	mu        sync.Mutex
	manifest  pluginapi.Manifest
	settings  map[string]any
	installs  int
	uninstall []bool
	events    []pluginapi.Event
	jobs      []string
	health    pluginapi.Health
	host      *pluginsdk.Host
	env       pluginsdk.Env
	// installGate, when set, holds the install hook until it is closed.
	installGate chan struct{}
	tile        pluginapi.DashboardTile
}

func (p *testPlugin) Dashboard(context.Context) pluginapi.DashboardTile {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tile
}

func (p *testPlugin) Manifest() pluginapi.Manifest { return p.manifest }
func (p *testPlugin) Health(context.Context) pluginapi.Health {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.health.Status == "" {
		return pluginapi.Health{Status: "ok", Message: "fine"}
	}
	return p.health
}
func (p *testPlugin) ApplySettings(_ context.Context, s map[string]any) error {
	if s["greeting"] == "reject" {
		return &pluginapi.FieldError{Field: "greeting", Msg: "plugin says no"}
	}
	p.mu.Lock()
	p.settings = s
	p.mu.Unlock()
	return nil
}
func (p *testPlugin) Install(ctx context.Context, log pluginsdk.Logf) error {
	p.mu.Lock()
	p.installs++
	gate := p.installGate
	p.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	log("install hook ran")
	if p.host != nil {
		if _, err := p.host.InstallPackages(ctx, "hello-pkg"); err != nil {
			return err
		}
	}
	return nil
}
func (p *testPlugin) Uninstall(_ context.Context, purge bool, log pluginsdk.Logf) error {
	p.mu.Lock()
	p.uninstall = append(p.uninstall, purge)
	p.mu.Unlock()
	log("uninstall hook ran")
	return nil
}
func (p *testPlugin) ShareConfig(_ context.Context, sh pluginapi.ShareInfo, o map[string]any) ([]string, error) {
	if o["scan"] == true {
		return []string{"vfs objects = virusfilter", "path = /evil", "virusfilter:share = " + sh.Name}, nil
	}
	return nil, nil
}
func (p *testPlugin) HandleEvent(_ context.Context, ev pluginapi.Event) error {
	p.mu.Lock()
	p.events = append(p.events, ev)
	p.mu.Unlock()
	return nil
}
func (p *testPlugin) RunJob(_ context.Context, kind string, params map[string]any, log pluginsdk.Logf) (string, error) {
	p.mu.Lock()
	p.jobs = append(p.jobs, kind)
	p.mu.Unlock()
	log("job %s with %v", kind, params)
	if params["fail"] == true {
		return "", errors.New("job failed")
	}
	return "job done", nil
}
func (p *testPlugin) API() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, admin, _ := pluginsdk.Identity(r)
		_ = json.NewEncoder(w).Encode(map[string]any{"path": r.URL.Path, "query": r.URL.RawQuery, "user": u, "admin": admin, "cookie": r.Header.Get("Cookie")})
	})
}

func testManifestFor(id, ver string) pluginapi.Manifest {
	return pluginapi.Manifest{
		ID: id, Name: "Example", Version: ver, Protocol: 1, Exec: "bin/example",
		Description: pluginapi.Text{"de": "Beispiel", "en": "Example"},
		Nav:         &pluginapi.Nav{Label: pluginapi.Text{"en": "Example"}, Icon: "puzzle"},
		UI:          pluginapi.UI{Mode: "iframe"},
		Settings: []pluginapi.Field{
			{Key: "greeting", Type: "string", Label: pluginapi.Text{"en": "Greeting"}, Default: "hello", Required: true},
			{Key: "token", Type: "password", Label: pluginapi.Text{"en": "Token"}, Secret: true},
			{Key: "level", Type: "int", Label: pluginapi.Text{"en": "Level"}, Default: 2, Min: intp(1), Max: intp(5)},
		},
		ShareOptions: []pluginapi.Field{{Key: "scan", Type: "bool", Label: pluginapi.Text{"en": "Scan"}, Default: false}},
		Jobs:         []pluginapi.Job{{Kind: "hello", Label: pluginapi.Text{"en": "Hello"}, Params: []pluginapi.Field{{Key: "fail", Type: "bool", Label: pluginapi.Text{"en": "Fail"}}}}},
		Events:       []string{pluginapi.EventShareChanged},
	}
}

func intp(i int) *int { return &i }

// ----- fake launcher running the SDK in-process

type fakeProcess struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
	pid    int
}

func (p *fakeProcess) Done() <-chan struct{}  { return p.done }
func (p *fakeProcess) Err() error             { return p.err }
func (p *fakeProcess) Signal(os.Signal) error { p.cancel(); return nil }
func (p *fakeProcess) Kill() error            { p.cancel(); return nil }
func (p *fakeProcess) PID() int               { return p.pid }

type fakeLauncher struct {
	mu      sync.Mutex
	plugins map[string]pluginsdk.Plugin
	starts  int
	procs   []*fakeProcess
	failAll bool
}

func envValue(env []string, key string) string {
	for _, e := range env {
		if strings.HasPrefix(e, key+"=") {
			return e[len(key)+1:]
		}
	}
	return ""
}

func (l *fakeLauncher) Start(ctx context.Context, spec StartSpec, out io.Writer) (Process, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failAll {
		return nil, errors.New("exec format error")
	}
	l.starts++
	p, ok := l.plugins[spec.ID]
	if !ok {
		return nil, fmt.Errorf("no test plugin %s", spec.ID)
	}
	env := pluginsdk.Env{
		PluginID: envValue(spec.Env, pluginapi.EnvPluginID), Socket: envValue(spec.Env, pluginapi.EnvSocket),
		CoreSocket: envValue(spec.Env, pluginapi.EnvCoreSocket), Token: envValue(spec.Env, pluginapi.EnvToken),
		DataDir: envValue(spec.Env, pluginapi.EnvDataDir), Protocol: 1,
	}
	if tp, ok := p.(*testPlugin); ok {
		tp.mu.Lock()
		tp.env = env
		tp.host = pluginsdk.NewHost(env)
		tp.mu.Unlock()
	}
	pctx, cancel := context.WithCancel(context.Background())
	proc := &fakeProcess{done: make(chan struct{}), cancel: cancel, pid: 1000 + l.starts}
	fmt.Fprintf(out, "plugin %s starting\n", spec.ID)
	go func() {
		err := pluginsdk.ServeOn(pctx, env, p)
		if err != nil {
			proc.err = err
		}
		close(proc.done)
	}()
	l.procs = append(l.procs, proc)
	return proc, nil
}

func (l *fakeLauncher) crashLast() {
	l.mu.Lock()
	p := l.procs[len(l.procs)-1]
	l.mu.Unlock()
	p.err = errors.New("exit status 2")
	p.cancel()
	<-p.done
}

// ----- fakes for clock, scheduler and host services

type fastClock struct{}

func (fastClock) Now() time.Time { return time.Now() }
func (fastClock) After(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Now()
	return ch
}

type fakeJobs struct {
	mu        sync.Mutex
	kinds     map[string]scheduler.Handler
	specs     map[string]scheduler.Kind
	schedules []*scheduler.Schedule
}

func newFakeJobs() *fakeJobs {
	return &fakeJobs{kinds: map[string]scheduler.Handler{}, specs: map[string]scheduler.Kind{}}
}
func (f *fakeJobs) Register(k scheduler.Kind, h scheduler.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kinds[k.Kind] = h
	f.specs[k.Kind] = k
}
func (f *fakeJobs) Unregister(prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.kinds {
		if strings.HasPrefix(k, prefix) {
			delete(f.kinds, k)
			delete(f.specs, k)
		}
	}
}
func (f *fakeJobs) List() ([]*scheduler.Schedule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*scheduler.Schedule(nil), f.schedules...), nil
}
func (f *fakeJobs) Create(spec scheduler.Spec) (*scheduler.Schedule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.kinds[spec.Kind]; !ok {
		return nil, errors.New("unknown kind")
	}
	s := &scheduler.Schedule{ID: fmt.Sprintf("s%d", len(f.schedules)+1), Name: spec.Name, Kind: spec.Kind, Params: spec.Params, Cron: spec.Cron, Enabled: true}
	f.schedules = append(f.schedules, s)
	return s, nil
}
func (f *fakeJobs) Delete(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, s := range f.schedules {
		if s.ID == id {
			f.schedules = append(f.schedules[:i], f.schedules[i+1:]...)
			return nil
		}
	}
	return errors.New("not found")
}
func (f *fakeJobs) DeleteByKindPrefix(prefix string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	var keep []*scheduler.Schedule
	for _, s := range f.schedules {
		if strings.HasPrefix(s.Kind, prefix) {
			n++
		} else {
			keep = append(keep, s)
		}
	}
	f.schedules = keep
	return n, nil
}
func (f *fakeJobs) handler(kind string) scheduler.Handler {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kinds[kind]
}

type fakeHost struct {
	mu        sync.Mutex
	unitDir   string
	installed []string
	removed   []string
	systemctl []string
	applied   int
	shares    []ShareRecord
}

func (h *fakeHost) Shares(context.Context) ([]ShareRecord, error) { return h.shares, nil }
func (h *fakeHost) Mounts(context.Context) ([]pluginapi.MountInfo, error) {
	return []pluginapi.MountInfo{{ID: "m1", MountPoint: "/media/x", Mounted: true}}, nil
}
func (h *fakeHost) ApplyShares(context.Context) error {
	h.mu.Lock()
	h.applied++
	h.mu.Unlock()
	return nil
}
func (h *fakeHost) InstallPackages(_ context.Context, pkgs []string) ([]string, []string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.installed = append(h.installed, pkgs...)
	return pkgs, nil, nil
}
func (h *fakeHost) RemovePackages(_ context.Context, pkgs []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removed = append(h.removed, pkgs...)
	return nil
}
func (h *fakeHost) Systemctl(_ context.Context, action, unit string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.systemctl = append(h.systemctl, action+" "+unit)
	return nil
}
func (h *fakeHost) UnitDir() string { return h.unitDir }

// ----- test rig

type rig struct {
	t        *testing.T
	dir      string
	paths    Paths
	launcher *fakeLauncher
	jobs     *fakeJobs
	host     *fakeHost
	m        *Manager
	ctx      context.Context
	cancel   context.CancelFunc
	plugin   *testPlugin
	applied  atomic.Int32
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	// macOS temp paths are long; unix socket paths are limited to ~104 bytes
	short, err := os.MkdirTemp("/tmp", "snas")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	paths := Paths{LibDir: filepath.Join(dir, "lib"), StateDir: filepath.Join(dir, "state"), EtcDir: filepath.Join(dir, "etc"), RunDir: filepath.Join(short, "run")}
	unitDir := filepath.Join(dir, "units")
	_ = os.MkdirAll(unitDir, 0o755)
	r := &rig{t: t, dir: dir, paths: paths, launcher: &fakeLauncher{plugins: map[string]pluginsdk.Plugin{}}, jobs: newFakeJobs(), host: &fakeHost{unitDir: unitDir}}
	r.plugin = &testPlugin{manifest: testManifestFor("example", "0.1.0")}
	r.launcher.plugins["example"] = r.plugin
	r.ctx, r.cancel = context.WithCancel(context.Background())
	r.m = New(Options{
		Paths: paths, Store: NewStore(state.New(paths.StateDir)), Launcher: r.launcher, Clock: fastClock{},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), CoreVersion: "v0.3.0", Arch: "arm64", Locale: "de",
		MemoryMB: func() int { return 4096 }, LookPath: func(s string) (string, error) { return "/bin/" + s, nil },
		Jobs: r.jobs, Host: r.host, OnShares: func(context.Context) error { r.applied.Add(1); return nil },
	})
	if err := r.m.Start(r.ctx); err != nil {
		t.Fatal(err)
	}
	go func() { _ = r.m.ServeCoreAPI(r.ctx) }()
	// wait for the core socket
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(paths.CoreSocket()); err == nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() { r.m.Stop(); r.cancel() })
	return r
}

func (r *rig) pkg(m pluginapi.Manifest) string {
	r.t.Helper()
	data, _ := json.Marshal(m)
	path := filepath.Join(r.dir, fmt.Sprintf("%s-%s.tar.gz", m.ID, m.Version))
	writeTar(r.t, path, []entry{
		{name: m.ID + "/plugin.json", content: string(data)},
		{name: m.ID + "/bin/example", content: "#!/bin/sh\n", mode: 0o755},
		{name: m.ID + "/ui/index.html", content: "<h1>ui</h1>"},
	})
	return path
}

func (r *rig) install(m pluginapi.Manifest) {
	r.t.Helper()
	if _, err := r.m.InstallFromFile(r.ctx, r.pkg(m), "", "test"); err != nil {
		r.t.Fatalf("install: %v", err)
	}
}

func (r *rig) view(id string) View {
	r.t.Helper()
	v, _, err := r.m.Get(r.ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return *v
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ----- tests

func TestInstallEnableLifecycle(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	v := r.view("example")
	if v.State != StateInstalled || v.Enabled || v.Version != "0.1.0" || v.UI.Mode != "iframe" || v.UI.Entry != "ui/index.html" || !v.Requirements.OK {
		t.Fatalf("after install: %+v", v)
	}
	if _, err := os.Stat(filepath.Join(r.paths.PluginDir("example"), "bin", "example")); err != nil {
		t.Fatal(err)
	}
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatalf("enable: %v", err)
	}
	v = r.view("example")
	if v.State != StateRunning || !v.Enabled || v.Health.Status != "ok" || v.Health.Message != "fine" {
		t.Fatalf("after enable: %+v", v)
	}
	// install hook ran once, through the core API it installed a package
	rec, _ := r.m.record("example")
	if !rec.InstalledHook || r.plugin.installs != 1 || len(rec.Packages) != 1 || rec.Packages[0] != "hello-pkg" {
		t.Fatalf("install hook: rec=%+v installs=%d", rec, r.plugin.installs)
	}
	if len(r.host.installed) != 1 || r.host.installed[0] != "hello-pkg" {
		t.Fatalf("host packages: %v", r.host.installed)
	}
	// settings were pushed with defaults
	r.plugin.mu.Lock()
	s := r.plugin.settings
	r.plugin.mu.Unlock()
	if s["greeting"] != "hello" || s["level"] != float64(2) {
		t.Fatalf("pushed settings: %v", s)
	}
	// job kinds registered with prefix
	if r.jobs.handler("plugin.example.hello") == nil {
		t.Fatal("job not registered")
	}
	// shares re-rendered because the plugin has share options
	waitFor(t, "share re-render", func() bool { return r.applied.Load() >= 1 })
	// log contains plugin output and core notes
	lines, _ := r.m.Log("example", 0)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "plugin example starting") || !strings.Contains(joined, "install: install hook ran") {
		t.Fatalf("log: %q", lines)
	}
	// enabling twice is fine (restarts), install hook not repeated
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	if r.plugin.installs != 1 {
		t.Fatal("install hook must run once")
	}
	// restart
	if err := r.m.Restart(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	if r.view("example").State != StateRunning {
		t.Fatal("not running after restart")
	}
	// disable
	if err := r.m.Disable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	v = r.view("example")
	if v.State != StateStopped || v.Enabled {
		t.Fatalf("after disable: %+v", v)
	}
	if r.jobs.handler("plugin.example.hello") != nil {
		t.Fatal("jobs must be unregistered on disable")
	}
	if err := r.m.Restart(r.ctx, "example"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("restart disabled: %v", err)
	}
	// a second Start (daemon restart) launches enabled plugins only
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	r.m.Stop()
	m2 := New(Options{Paths: r.paths, Store: NewStore(state.New(r.paths.StateDir)), Launcher: r.launcher, Clock: fastClock{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), CoreVersion: "v0.3.0", Arch: "arm64", Jobs: newFakeJobs()})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if err := m2.Start(ctx2); err != nil {
		t.Fatal(err)
	}
	in, _ := m2.get("example")
	if err := m2.waitRunning(in); err != nil {
		t.Fatalf("autostart: %v", err)
	}
	m2.Stop()
}

func TestSettings(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	// settings work while the plugin is stopped (stored only)
	vals, schema, err := r.m.Settings("example")
	if err != nil || vals["greeting"] != "hello" || vals["token"] != "" || len(schema) != 3 {
		t.Fatalf("defaults: %v %v %v", vals, schema, err)
	}
	if _, err := r.m.UpdateSettings(r.ctx, "example", map[string]any{"level": 9}); err == nil || !errors.Is(err, pluginapi.ErrInvalidValue) {
		t.Fatalf("range: %v", err)
	}
	if _, err := r.m.UpdateSettings(r.ctx, "example", map[string]any{"nope": 1}); err == nil {
		t.Fatal("unknown key accepted")
	}
	out, err := r.m.UpdateSettings(r.ctx, "example", map[string]any{"greeting": "moin", "token": "s3cret", "level": "4"})
	if err != nil || out["token"] != pluginapi.SecretPlaceholder || out["greeting"] != "moin" || out["level"] != 4 {
		t.Fatalf("update: %v %v", out, err)
	}
	stored, _ := r.m.store.Settings("example")
	if stored["token"] != "s3cret" {
		t.Fatalf("stored: %v", stored)
	}
	// placeholder keeps the secret
	out, _ = r.m.UpdateSettings(r.ctx, "example", map[string]any{"greeting": "servus", "token": pluginapi.SecretPlaceholder})
	stored, _ = r.m.store.Settings("example")
	if stored["token"] != "s3cret" || out["greeting"] != "servus" {
		t.Fatalf("placeholder: %v", stored)
	}
	// running plugin receives pushes and may reject
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	r.plugin.mu.Lock()
	got := r.plugin.settings["greeting"]
	r.plugin.mu.Unlock()
	if got != "servus" {
		t.Fatalf("handshake push: %v", got)
	}
	if _, err := r.m.UpdateSettings(r.ctx, "example", map[string]any{"greeting": "reject"}); err == nil {
		t.Fatal("plugin rejection not propagated")
	} else {
		var fe *pluginapi.FieldError
		if !errors.As(err, &fe) || fe.Field != "greeting" || fe.Msg != "plugin says no" {
			t.Fatalf("rejection: %v", err)
		}
	}
	stored, _ = r.m.store.Settings("example")
	if stored["greeting"] != "servus" {
		t.Fatal("rejected settings must not be stored")
	}
	// accepted settings of a running plugin with share options re-render the shares
	waitFor(t, "share re-render after enable", func() bool { return r.applied.Load() >= 1 })
	time.Sleep(50 * time.Millisecond)
	before := r.applied.Load()
	if _, err := r.m.UpdateSettings(r.ctx, "example", map[string]any{"greeting": "ahoi"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "share re-render after a settings change", func() bool { return r.applied.Load() > before })
	if _, err := r.m.UpdateSettings(r.ctx, "example", map[string]any{"greeting": "hi"}); err != nil {
		t.Fatal(err)
	}
	r.plugin.mu.Lock()
	got = r.plugin.settings["greeting"]
	r.plugin.mu.Unlock()
	if got != "hi" {
		t.Fatalf("push after update: %v", got)
	}
}

func TestShareHooksAndEvents(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	// options of a not-running plugin are preserved, not validated
	opts, err := r.m.ValidateShareOptions(map[string]map[string]any{"example": {"scan": "yes"}, "ghost": {"x": 1}})
	if err != nil || opts["example"]["scan"] != true || opts["ghost"]["x"] != 1 {
		t.Fatalf("validate: %v %v", opts, err)
	}
	if _, err := r.m.ValidateShareOptions(map[string]map[string]any{"example": {"bogus": 1}}); err == nil {
		t.Fatal("unknown option accepted")
	}
	if o, err := r.m.ValidateShareOptions(nil); o != nil || err != nil {
		t.Fatal("nil in, nil out")
	}
	share := pluginapi.ShareInfo{ID: "s1", Name: "media", Path: "/srv/media"}
	if frag := r.m.ShareFragments(r.ctx, share, opts); len(frag) != 0 {
		t.Fatalf("stopped plugin must contribute nothing, got %v", frag)
	}
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	frag := r.m.ShareFragments(r.ctx, share, map[string]map[string]any{"example": {"scan": true}})
	want := []string{"# plugin example", "vfs objects = virusfilter", "virusfilter:share = media"}
	if strings.Join(frag, "|") != strings.Join(want, "|") {
		t.Fatalf("fragments: %v", frag)
	}
	if frag := r.m.ShareFragments(r.ctx, share, nil); len(frag) != 0 {
		t.Fatalf("default options yield nothing, got %v", frag)
	}
	if !r.m.HasShareOptions() {
		t.Fatal("HasShareOptions")
	}
	lines, _ := r.m.Log("example", 0)
	if !strings.Contains(strings.Join(lines, "\n"), "rejected smb.conf line for media: path = /evil") {
		t.Fatalf("rejected line not logged: %v", lines)
	}
	// events
	r.m.Emit(pluginapi.Event{Type: pluginapi.EventShareChanged, Payload: json.RawMessage(`{"action":"created"}`)})
	r.m.Emit(pluginapi.Event{Type: pluginapi.EventUserDeleted}) // not subscribed
	waitFor(t, "event", func() bool { r.plugin.mu.Lock(); defer r.plugin.mu.Unlock(); return len(r.plugin.events) == 1 })
	r.plugin.mu.Lock()
	ev := r.plugin.events[0]
	r.plugin.mu.Unlock()
	if ev.Type != pluginapi.EventShareChanged || string(ev.Payload) != `{"action":"created"}` {
		t.Fatalf("event: %+v", ev)
	}
}

func TestJobsAndCoreAPISchedules(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	h := r.jobs.handler("plugin.example.hello")
	spec := r.jobs.specs["plugin.example.hello"]
	if spec.Source != "plugin:example" || len(spec.Params) != 1 || spec.Params[0].Type != scheduler.ParamBool {
		t.Fatalf("kind: %+v", spec)
	}
	var logged []string
	msg, err := h(WithRunID(r.ctx, "run-1"), json.RawMessage(`{"fail":false}`), func(l string) { logged = append(logged, l) })
	if err != nil || msg != "job done" || len(logged) != 1 || !strings.Contains(logged[0], "job hello with map[fail:false]") {
		t.Fatalf("job: %q %v %v", msg, err, logged)
	}
	if _, err := h(r.ctx, json.RawMessage(`{"fail":true}`), func(string) {}); err == nil {
		t.Fatal("failed job must error")
	}
	// the plugin creates a schedule for its own kind through the core API
	host := r.plugin.host
	si, err := host.CreateSchedule(r.ctx, pluginapi.ScheduleRequest{Name: "nightly", Kind: "hello", Cron: "0 3 * * *", Params: map[string]any{"fail": false}})
	if err != nil || si.Kind != "hello" || si.ID == "" {
		t.Fatalf("create schedule: %v %+v", err, si)
	}
	if _, err := host.CreateSchedule(r.ctx, pluginapi.ScheduleRequest{Name: "x", Kind: "other", Cron: "@daily"}); err == nil {
		t.Fatal("undeclared kind accepted")
	}
	list, err := host.Schedules(r.ctx)
	if err != nil || len(list) != 1 || list[0].Params["fail"] != false {
		t.Fatalf("list: %v %+v", err, list)
	}
	if err := host.DeleteSchedule(r.ctx, si.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := host.Schedules(r.ctx); len(list) != 0 {
		t.Fatal("delete")
	}
	// after disable the handler refuses
	_ = r.m.Disable(r.ctx, "example")
	if _, err := h(r.ctx, nil, func(string) {}); err == nil {
		t.Fatal("handler must fail while stopped")
	}
}

func TestCoreAPI(t *testing.T) {
	r := newRig(t)
	r.host.shares = []ShareRecord{{Info: pluginapi.ShareInfo{ID: "s1", Name: "media", Path: "/srv/media", Enabled: true, SMB: true}, Plugins: map[string]map[string]any{"example": {"scan": true}, "other": {"x": 1}}}}
	r.install(testManifestFor("example", "0.1.0"))
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	host := r.plugin.host
	info, err := host.Info(r.ctx)
	if err != nil || info.PluginID != "example" || info.CoreVersion != "v0.3.0" || info.Locale != "de" {
		t.Fatalf("info: %v %+v", err, info)
	}
	shares, err := host.Shares(r.ctx)
	if err != nil || len(shares) != 1 || shares[0].Options["scan"] != true || shares[0].Options["x"] != nil {
		t.Fatalf("shares: %v %+v", err, shares)
	}
	mounts, err := host.Mounts(r.ctx)
	if err != nil || len(mounts) != 1 || mounts[0].ID != "m1" {
		t.Fatalf("mounts: %v %+v", err, mounts)
	}
	if err := host.ApplyShares(r.ctx); err != nil || r.host.applied != 1 {
		t.Fatalf("apply: %v %d", err, r.host.applied)
	}
	settings, err := host.Settings(r.ctx)
	if err != nil || settings["greeting"] != "hello" {
		t.Fatalf("settings: %v %v", err, settings)
	}
	// units
	unit := "[Unit]\nDescription=Example\n\n[Service]\nExecStart=/bin/true\n"
	if err := host.WriteUnit(r.ctx, "example-helper.service", unit); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(r.host.unitDir, "example-helper.service"))
	if !strings.Contains(string(data), "[Unit]\nX-SimpleNAS-Plugin=example\nDescription=Example") {
		t.Fatalf("unit content: %q", data)
	}
	if err := host.WriteUnit(r.ctx, "../evil.service", unit); err == nil {
		t.Fatal("bad unit name accepted")
	}
	if err := host.WriteUnit(r.ctx, "evil.conf", unit); err == nil {
		t.Fatal("bad unit suffix accepted")
	}
	_ = os.WriteFile(filepath.Join(r.host.unitDir, "foreign.service"), []byte("[Unit]\nDescription=x\n"), 0o644)
	if err := host.WriteUnit(r.ctx, "foreign.service", unit); err == nil {
		t.Fatal("overwriting a foreign unit accepted")
	}
	if err := host.UnitAction(r.ctx, "foreign.service", "start"); err == nil {
		t.Fatal("acting on a foreign unit accepted")
	}
	if err := host.UnitAction(r.ctx, "example-helper.service", "format"); err == nil {
		t.Fatal("bad action accepted")
	}
	if err := host.UnitAction(r.ctx, "example-helper.service", "start"); err != nil {
		t.Fatal(err)
	}
	if err := host.DeleteUnit(r.ctx, "foreign.service"); err == nil {
		t.Fatal("deleting a foreign unit accepted")
	}
	if err := host.DeleteUnit(r.ctx, "example-helper.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(r.host.unitDir, "example-helper.service")); err == nil {
		t.Fatal("unit not removed")
	}
	joined := strings.Join(r.host.systemctl, ";")
	if !strings.Contains(joined, "daemon-reload ") || !strings.Contains(joined, "start example-helper.service") || !strings.Contains(joined, "stop example-helper.service") {
		t.Fatalf("systemctl calls: %v", r.host.systemctl)
	}
	// packages: validation and recording
	if _, err := host.InstallPackages(r.ctx, "Bad Name"); err == nil {
		t.Fatal("bad package name accepted")
	}
	if _, err := host.InstallPackages(r.ctx, "clamav-daemon"); err != nil {
		t.Fatal(err)
	}
	rec, _ := r.m.record("example")
	if strings.Join(rec.Packages, ",") != "clamav-daemon,hello-pkg" {
		t.Fatalf("recorded packages: %v", rec.Packages)
	}
	if err := host.Log(r.ctx, "warn", "something odd"); err != nil {
		t.Fatal(err)
	}
	lines, _ := r.m.Log("example", 1)
	if lines[0] != "warn: something odd" {
		t.Fatalf("log: %v", lines)
	}
	// wrong token
	bad := pluginsdk.NewHost(pluginsdk.Env{CoreSocket: r.paths.CoreSocket(), Token: "nope"})
	if _, err := bad.Info(r.ctx); err == nil {
		t.Fatal("bad token accepted")
	}
	// token of a stopped plugin stops working
	_ = r.m.Disable(r.ctx, "example")
	if _, err := host.Info(r.ctx); err == nil {
		t.Fatal("token still valid after stop")
	}
}

// TestDashboardTiles: the overview page gets the tiles of running plugins
// that declare ui.dashboard, bounded and with a known status only.
func TestDashboardTiles(t *testing.T) {
	r := newRig(t)
	mf := testManifestFor("example", "0.1.0")
	mf.UI.Dashboard = true
	r.plugin.manifest = mf
	r.install(mf)
	if tiles := r.m.Dashboard(r.ctx, true); len(tiles) != 0 {
		t.Fatalf("a stopped plugin has no tile: %+v", tiles)
	}
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	items := make([]pluginapi.DashboardItem, 0, 12)
	for i := 0; i < 12; i++ {
		items = append(items, pluginapi.DashboardItem{Label: pluginapi.Text{"de": "Wert", "en": "Value"}, Value: pluginapi.Plain(strconv.Itoa(i)), Icon: "bug"})
	}
	r.plugin.mu.Lock()
	r.plugin.tile = pluginapi.DashboardTile{Status: "fantastic", Message: pluginapi.Text{"en": "all good"}, Items: items}
	r.plugin.mu.Unlock()
	tiles := r.m.Dashboard(r.ctx, true)
	if len(tiles) != 1 || tiles[0].Plugin != "example" || tiles[0].Name != "Example" || tiles[0].Nav == nil || tiles[0].Status != "" ||
		len(tiles[0].Items) != pluginapi.MaxDashboardItems || tiles[0].Items[3].Value.Get("de") != "3" || tiles[0].Message.Get("de") != "all good" {
		t.Fatalf("tiles: %+v", tiles)
	}
	r.plugin.mu.Lock()
	r.plugin.tile = pluginapi.DashboardTile{Status: pluginapi.HealthDegraded}
	r.plugin.mu.Unlock()
	if tiles := r.m.Dashboard(r.ctx, true); len(tiles) != 1 || tiles[0].Status != pluginapi.HealthDegraded || tiles[0].Items == nil {
		t.Fatalf("empty tile: %+v", tiles)
	}
	// non-admins only see tiles of plugins that open their page to users
	if tiles := r.m.Dashboard(r.ctx, false); len(tiles) != 0 {
		t.Fatalf("non-admin: %+v", tiles)
	}
	// route
	mux := http.NewServeMux()
	wrap := func(h http.HandlerFunc) http.HandlerFunc { return h }
	r.m.RegisterRoutes(mux, wrap, wrap, func(*http.Request) Identity { return Identity{User: "alice", Admin: true} })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/plugins/dashboard", nil))
	var out struct {
		Tiles []DashboardView `json:"tiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || len(out.Tiles) != 1 || out.Tiles[0].Plugin != "example" {
		t.Fatalf("route: %d %s", rec.Code, rec.Body.String())
	}
	// a plugin without ui.dashboard is never asked
	if err := r.m.Disable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	if tiles := r.m.Dashboard(r.ctx, true); len(tiles) != 0 {
		t.Fatalf("disabled plugin: %+v", tiles)
	}
}

func TestRoutesAndProxy(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	mux := http.NewServeMux()
	admin := true
	wrap := func(h http.HandlerFunc) http.HandlerFunc { return h }
	identity := func(*http.Request) Identity {
		return Identity{User: "alice", Admin: admin, Groups: []string{"nas-admins"}}
	}
	r.m.RegisterRoutes(mux, wrap, wrap, identity)
	mux.HandleFunc("GET /plugins/{id}/ui/{path...}", r.m.ServeUI(identity))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	get := func(path string, hdr map[string]string) (int, map[string]any) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		b, _ := io.ReadAll(resp.Body)
		_ = json.Unmarshal(b, &out)
		if out == nil {
			out = map[string]any{"_raw": string(b)}
		}
		return resp.StatusCode, out
	}
	post := func(path string, body any) (int, map[string]any) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		}
		req, _ := http.NewRequest("POST", srv.URL+path, rd)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, out := get("/api/v1/plugins", nil)
	if code != 200 || len(out["plugins"].([]any)) != 1 || out["protocol"] != float64(1) || out["catalog_configured"] != false {
		t.Fatalf("list: %d %v", code, out)
	}
	code, _ = get("/api/v1/plugins/example/api/hello", nil)
	if code != 503 {
		t.Fatalf("proxy while stopped: %d", code)
	}
	code, out = post("/api/v1/plugins/example/enable", nil)
	if code != 200 || out["plugin"].(map[string]any)["state"] != "running" {
		t.Fatalf("enable: %d %v", code, out)
	}
	code, out = get("/api/v1/plugins/example/api/hello/world?x=1", map[string]string{"Cookie": "simplenas_session=secret"})
	if code != 200 || out["path"] != "/hello/world" || out["query"] != "x=1" || out["user"] != "alice" || out["admin"] != true || out["cookie"] != "" {
		t.Fatalf("proxy: %d %v", code, out)
	}
	code, out = get("/plugins/example/ui/", nil)
	if code != 200 || !strings.Contains(out["_raw"].(string), "<h1>ui</h1>") {
		t.Fatalf("ui: %d %v", code, out)
	}
	if code, _ := get("/plugins/example/ui/../plugin.json", nil); code != 404 {
		t.Fatalf("ui traversal: %d", code)
	}
	if code, _ := get("/plugins/example/ui/missing.js", nil); code != 404 {
		t.Fatalf("ui missing: %d", code)
	}
	// non-admin: plugin without ui.users is hidden
	admin = false
	code, out = get("/api/v1/plugins", nil)
	if code != 200 || len(out["plugins"].([]any)) != 0 {
		t.Fatalf("user list: %d %v", code, out)
	}
	if code, _ := get("/api/v1/plugins/example/api/hello", nil); code != 403 {
		t.Fatalf("user proxy: %d", code)
	}
	if code, _ := get("/plugins/example/ui/", nil); code != 403 {
		t.Fatalf("user ui: %d", code)
	}
	admin = true
	// settings routes
	code, out = get("/api/v1/plugins/example/settings", nil)
	if code != 200 || out["settings"].(map[string]any)["greeting"] != "hello" || len(out["schema"].([]any)) != 3 {
		t.Fatalf("settings: %d %v", code, out)
	}
	req, _ := http.NewRequest("PUT", srv.URL+"/api/v1/plugins/example/settings", strings.NewReader(`{"settings":{"level":99}}`))
	resp, _ := http.DefaultClient.Do(req)
	var eb map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&eb)
	resp.Body.Close()
	if resp.StatusCode != 400 || eb["code"] != "invalid_settings" || eb["field"] != "level" {
		t.Fatalf("settings error: %d %v", resp.StatusCode, eb)
	}
	code, out = get("/api/v1/plugins/example/log?tail=1", nil)
	if code != 200 || len(out["lines"].([]any)) != 1 {
		t.Fatalf("log: %d %v", code, out)
	}
	code, out = get("/api/v1/plugins/nope", nil)
	if code != 404 || out["code"] != "not_found" {
		t.Fatalf("unknown plugin: %d %v", code, out)
	}
	if code, _ := get("/api/v1/plugins/catalog", nil); code != 200 {
		t.Fatalf("catalog without url should answer with an error field: %d", code)
	}
	// delete
	req, _ = http.NewRequest("DELETE", srv.URL+"/api/v1/plugins/example?purge=true", nil)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if code, _ := get("/api/v1/plugins/example", nil); code != 404 {
		t.Fatal("still there")
	}
}

func TestUninstallPurge(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	_, _ = r.m.UpdateSettings(r.ctx, "example", map[string]any{"greeting": "x"})
	_ = os.WriteFile(filepath.Join(r.host.unitDir, "ex.service"), []byte("[Unit]\nX-SimpleNAS-Plugin=example\n"), 0o644)
	_ = os.WriteFile(filepath.Join(r.host.unitDir, "other.service"), []byte("[Unit]\nX-SimpleNAS-Plugin=other\n"), 0o644)
	if _, err := r.jobs.Create(scheduler.Spec{Name: "n", Kind: "plugin.example.hello", Cron: "@daily"}); err != nil {
		t.Fatal(err)
	}
	// uninstall of a stopped plugin starts it for the hook
	_ = r.m.Disable(r.ctx, "example")
	if err := r.m.Uninstall(r.ctx, "example", true); err != nil {
		t.Fatal(err)
	}
	if len(r.plugin.uninstall) != 1 || !r.plugin.uninstall[0] {
		t.Fatalf("uninstall hook: %v", r.plugin.uninstall)
	}
	for _, p := range []string{r.paths.PluginDir("example"), filepath.Join(r.paths.StateDir, "plugins", "example"), r.paths.SecretsDir("example"), filepath.Join(r.host.unitDir, "ex.service")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s still exists", p)
		}
	}
	if _, err := os.Stat(filepath.Join(r.host.unitDir, "other.service")); err != nil {
		t.Error("foreign unit removed")
	}
	if len(r.host.removed) != 1 || r.host.removed[0] != "hello-pkg" {
		t.Errorf("packages removed: %v", r.host.removed)
	}
	if list, _ := r.jobs.List(); len(list) != 0 {
		t.Error("schedules not deleted")
	}
	recs, _ := r.m.store.Records()
	if len(recs) != 0 {
		t.Error("record not deleted")
	}
	if _, _, err := r.m.Get(r.ctx, "example"); !errors.Is(err, ErrNotFound) {
		t.Error("instance still known")
	}
	if err := r.m.Uninstall(r.ctx, "example", false); !errors.Is(err, ErrNotFound) {
		t.Error("second uninstall")
	}
}

func TestUpdateAndRollback(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	// update to 0.2.0: the served manifest must match the package
	r.plugin.manifest = testManifestFor("example", "0.2.0")
	if _, err := r.m.InstallFromFile(r.ctx, r.pkg(testManifestFor("example", "0.2.0")), "", "test"); err != nil {
		t.Fatalf("update: %v", err)
	}
	v := r.view("example")
	if v.Version != "0.2.0" || v.State != StateRunning || !v.Enabled {
		t.Fatalf("after update: %+v", v)
	}
	if r.plugin.installs != 2 {
		t.Fatalf("install hook should run again after update, ran %d", r.plugin.installs)
	}
	// a broken update (plugin serves the old version) rolls back
	if _, err := r.m.InstallFromFile(r.ctx, r.pkg(testManifestFor("example", "0.3.0")), "", "test"); err == nil {
		t.Fatal("broken update accepted")
	}
	waitFor(t, "rollback running", func() bool { return r.view("example").State == StateRunning })
	v = r.view("example")
	if v.Version != "0.2.0" {
		t.Fatalf("rollback: %+v", v)
	}
	if _, err := os.Stat(r.paths.PluginDir("example") + ".prev"); err == nil {
		t.Fatal(".prev must be gone after rollback")
	}
	// wrong checksum
	if _, err := r.m.InstallFromFile(r.ctx, r.pkg(testManifestFor("example", "0.2.0")), strings.Repeat("0", 64), "test"); !errors.Is(err, ErrBadPackage) {
		t.Fatalf("checksum: %v", err)
	}
	// requirements refused at install time
	m := testManifestFor("heavy", "1.0.0")
	m.Requires = pluginapi.Requirements{MinMemoryMB: 99999, Arch: []string{"amd64"}, Core: ">=9.0.0", Commands: []string{"clamd"}}
	r.m.lookPath = func(string) (string, error) { return "", errors.New("nope") }
	_, err := r.m.InstallFromFile(r.ctx, r.pkg(m), "", "test")
	if !errors.Is(err, ErrRequirements) {
		t.Fatalf("requirements: %v", err)
	}
	for _, s := range []string{"99999 MB", "amd64", ">=9.0.0", "command not found: clamd"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("missing problem %q in %v", s, err)
		}
	}
}

// A slow install hook (apt, downloads) is not a failed start: enabling
// returns once the start wait is over although the hook still runs, and an
// update is not rolled back under it.
func TestSlowInstallHook(t *testing.T) {
	r := newRig(t)
	r.m.startWait = 300 * time.Millisecond
	r.install(testManifestFor("example", "0.1.0"))
	gate := make(chan struct{})
	r.plugin.mu.Lock()
	r.plugin.installGate = gate
	r.plugin.mu.Unlock()
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatalf("enable while the install hook runs: %v", err)
	}
	if v := r.view("example"); v.State != StateStarting || v.Error == nil || *v.Error != installingState {
		t.Fatalf("while installing: %+v", v)
	}
	close(gate)
	waitFor(t, "running after the hook", func() bool { return r.view("example").State == StateRunning })

	// update whose hook takes long: the new version stays
	gate2 := make(chan struct{})
	r.plugin.mu.Lock()
	r.plugin.installGate = gate2
	r.plugin.mu.Unlock()
	r.plugin.manifest = testManifestFor("example", "0.2.0")
	if _, err := r.m.InstallFromFile(r.ctx, r.pkg(testManifestFor("example", "0.2.0")), "", "test"); err != nil {
		t.Fatalf("update with a slow install hook: %v", err)
	}
	if v := r.view("example"); v.Version != "0.2.0" || v.State != StateStarting {
		t.Fatalf("during the update's hook: %+v", v)
	}
	close(gate2)
	waitFor(t, "running after the update", func() bool { return r.view("example").State == StateRunning })
	if v := r.view("example"); v.Version != "0.2.0" || r.plugin.installs != 2 {
		t.Fatalf("after the update: %+v installs=%d", v, r.plugin.installs)
	}
}

func TestCrashRestartAndGiveUp(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatal(err)
	}
	r.launcher.crashLast()
	waitFor(t, "restart", func() bool {
		r.launcher.mu.Lock()
		defer r.launcher.mu.Unlock()
		return r.launcher.starts == 2
	})
	waitFor(t, "running again", func() bool { return r.view("example").State == StateRunning })
	lines, _ := r.m.Log("example", 0)
	if !strings.Contains(strings.Join(lines, "\n"), "core: plugin exit status 2") {
		t.Fatalf("crash not logged: %v", lines)
	}
	// one crash so far; crashes 2..5 within the window make the supervisor give up
	for total := 1; total < crashLimit; total++ {
		waitFor(t, "running", func() bool { return r.view("example").State == StateRunning })
		// Read the counter first: the restart can be faster than this goroutine.
		r.launcher.mu.Lock()
		n := r.launcher.starts
		r.launcher.mu.Unlock()
		r.launcher.crashLast()
		if total+1 < crashLimit {
			waitFor(t, "restart", func() bool {
				r.launcher.mu.Lock()
				defer r.launcher.mu.Unlock()
				return r.launcher.starts > n
			})
		}
	}
	waitFor(t, "error state", func() bool { return r.view("example").State == StateError })
	v := r.view("example")
	if v.Error == nil || !strings.Contains(*v.Error, "crashed 5 times") || !v.Enabled {
		t.Fatalf("give up: %+v", v)
	}
	// enable again clears the crash counter
	if err := r.m.Enable(r.ctx, "example"); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
}

func TestIncompatibleAndStartFailure(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	r.plugin.manifest = testManifestFor("other", "0.1.0")
	err := r.m.Enable(r.ctx, "example")
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("enable: %v", err)
	}
	v := r.view("example")
	if v.State != StateIncompatible || v.Error == nil || !strings.Contains(*v.Error, `reports id "other"`) {
		t.Fatalf("incompatible: %+v", v)
	}
	r.plugin.manifest = testManifestFor("example", "0.1.0")
	r.launcher.failAll = true
	err = r.m.Enable(r.ctx, "example")
	if err == nil || r.view("example").State != StateError {
		t.Fatalf("start failure: %v %+v", err, r.view("example"))
	}
}

func TestCatalogAndTasks(t *testing.T) {
	r := newRig(t)
	pkgPath := r.pkg(testManifestFor("example", "0.1.0"))
	sum, _ := SHA256File(pkgPath)
	var catalogJSON string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/plugins.json":
			_, _ = io.WriteString(w, catalogJSON)
		case "/example.tar.gz":
			http.ServeFile(w, req, pkgPath)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	catalogJSON = fmt.Sprintf(`{"plugins":[
	 {"id":"example","name":"Example","version":"0.1.0","assets":{"linux-arm64":{"url":"%s/example.tar.gz","sha256":"%s"}},"requires":{"core":">=0.1.0","protocol":1}},
	 {"id":"amd-only","name":"X","version":"1.0.0","assets":{"linux-amd64":{"url":"u","sha256":"s"}}},
	 {"id":"future","name":"F","version":"1.0.0","assets":{"linux-arm64":{"url":"u","sha256":"s"}},"requires":{"core":">=9.0.0","protocol":2}},
	 {"id":"BAD ID","name":"bad","version":"1.0.0","assets":{}}]}`, srv.URL, sum)
	r.m.catalogURL = srv.URL + "/plugins.json"
	r.m.httpc = srv.Client()
	view := r.m.Catalog(r.ctx)
	if view.Error != nil || len(view.Plugins) != 3 {
		t.Fatalf("catalog: %+v", view)
	}
	byID := map[string]CatalogEntry{}
	for _, e := range view.Plugins {
		byID[e.ID] = e
	}
	if !byID["example"].Installable || byID["amd-only"].Installable || byID["future"].Installable || len(byID["future"].Problems) != 2 {
		t.Fatalf("installable flags: %+v", byID)
	}
	task, err := r.m.InstallFromCatalog(r.ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "task", func() bool { tk, _ := r.m.Task(task.ID); return tk.OK != nil })
	tk, _ := r.m.Task(task.ID)
	if !*tk.OK || tk.Phase != "done" || tk.PluginID != "example" {
		t.Fatalf("task: %+v", tk)
	}
	view = r.m.Catalog(r.ctx)
	for _, e := range view.Plugins {
		if e.ID == "example" && (e.InstalledVersion != "0.1.0" || e.UpdateAvailable) {
			t.Fatalf("installed state: %+v", e)
		}
	}
	// newer catalog version → update available
	catalogJSON = strings.Replace(catalogJSON, `"version":"0.1.0"`, `"version":"0.2.0"`, 1)
	for _, e := range r.m.Catalog(r.ctx).Plugins {
		if e.ID == "example" && !e.UpdateAvailable {
			t.Fatal("update_available expected")
		}
	}
	if _, err := r.m.InstallFromCatalog(r.ctx, "amd-only"); !errors.Is(err, ErrRequirements) {
		t.Fatalf("amd-only: %v", err)
	}
	if _, err := r.m.InstallFromCatalog(r.ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ghost: %v", err)
	}
	// url install with a wrong checksum fails as a task
	task = r.m.InstallFromURL(srv.URL+"/example.tar.gz", strings.Repeat("1", 64), "url", "")
	waitFor(t, "task", func() bool { tk, _ := r.m.Task(task.ID); return tk.OK != nil })
	tk, _ = r.m.Task(task.ID)
	if *tk.OK || tk.Phase != "failed" || !strings.Contains(tk.Message, "checksum mismatch") {
		t.Fatalf("bad checksum task: %+v", tk)
	}
	task = r.m.InstallFromURL(srv.URL+"/missing.tar.gz", "", "url", "")
	waitFor(t, "task", func() bool { tk, _ := r.m.Task(task.ID); return tk.OK != nil })
	if tk, _ := r.m.Task(task.ID); *tk.OK {
		t.Fatal("404 download must fail")
	}
	if _, ok := r.m.Task("nope"); ok {
		t.Fatal("unknown task")
	}
	// no catalog configured
	r.m.catalogURL = ""
	if v := r.m.Catalog(r.ctx); v.Error == nil || !strings.Contains(*v.Error, "no plugin catalog") {
		t.Fatalf("no catalog: %+v", v)
	}
}

func TestInjectUnitMarkerAndApt(t *testing.T) {
	out, err := InjectUnitMarker("[Unit]\nDescription=x\nX-SimpleNAS-Plugin=forged\n[Service]\nExecStart=/bin/true", "p")
	if err != nil || out != "[Unit]\nX-SimpleNAS-Plugin=p\nDescription=x\n[Service]\nExecStart=/bin/true\n" {
		t.Fatalf("inject: %q %v", out, err)
	}
	out, _ = InjectUnitMarker("[Service]\nExecStart=/bin/true\n", "p")
	if !strings.HasPrefix(out, "[Unit]\nX-SimpleNAS-Plugin=p\n\n[Service]") {
		t.Fatalf("inject without unit section: %q", out)
	}
	if _, err := InjectUnitMarker("[Unit]\x00", "p"); err == nil {
		t.Fatal("control char accepted")
	}
	// apt with a fake runner
	dir := t.TempDir()
	rec := filepath.Join(dir, "installed-packages")
	_ = os.WriteFile(rec, []byte("slapd\n"), 0o644)
	state := map[string]bool{"slapd": true}
	var calls []string
	run := func(ctx context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch name {
		case "dpkg-query":
			if state[args[len(args)-1]] {
				return "installed\n", nil
			}
			return "not-installed\n", nil
		case "apt-get":
			for _, a := range args {
				if a == "clamav-daemon" || a == "slapd" {
					state[a] = true
				}
			}
			return "", nil
		}
		return "", nil
	}
	installed, already, err := InstallAptPackages(context.Background(), run, rec, []string{"slapd", "clamav-daemon", "nonexistent"})
	if err != nil || strings.Join(installed, ",") != "clamav-daemon" || strings.Join(already, ",") != "slapd" {
		t.Fatalf("apt: %v %v %v", installed, already, err)
	}
	data, _ := os.ReadFile(rec)
	if string(data) != "slapd\nclamav-daemon\n" {
		t.Fatalf("record: %q", data)
	}
	aptCall := ""
	for _, c := range calls {
		if strings.HasPrefix(c, "apt-get") {
			aptCall = c
		}
	}
	if !strings.Contains(aptCall, "install -y --no-install-recommends clamav-daemon nonexistent") || strings.Contains(aptCall, "slapd") {
		t.Fatalf("apt call: %s", aptCall)
	}
	installed, already, err = InstallAptPackages(context.Background(), run, rec, []string{"slapd"})
	if err != nil || len(installed) != 0 || len(already) != 1 {
		t.Fatalf("already: %v %v %v", installed, already, err)
	}
	if err := RemoveAptPackages(context.Background(), run, []string{"clamav-daemon"}); err != nil || !strings.Contains(calls[len(calls)-1], "remove -y clamav-daemon") {
		t.Fatalf("remove: %v %v", err, calls[len(calls)-1])
	}
}

func TestCLIOffline(t *testing.T) {
	r := newRig(t)
	r.install(testManifestFor("example", "0.1.0"))
	r.cancel() // "daemon" gone: core socket closes
	r.m.Stop()
	waitFor(t, "socket gone", func() bool { _, err := os.Stat(r.paths.CoreSocket()); return err != nil })
	opts := Options{Paths: r.paths, Store: NewStore(state.New(r.paths.StateDir)), Launcher: r.launcher, Clock: fastClock{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), CoreVersion: "v0.3.0", Arch: "arm64", Host: r.host}
	var out strings.Builder
	if rc := CLI(context.Background(), []string{"list"}, opts, &out); rc != 0 || !strings.Contains(out.String(), "example") || !strings.Contains(out.String(), "daemon not running") {
		t.Fatalf("list: %d %s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), []string{"enable", "example"}, opts, &out); rc != 0 {
		t.Fatalf("enable: %d %s", rc, out.String())
	}
	recs, _ := opts.Store.Records()
	if !recs["example"].Enabled {
		t.Fatal("record not enabled")
	}
	out.Reset()
	if rc := CLI(context.Background(), []string{"enable", "ghost"}, opts, &out); rc != 1 {
		t.Fatalf("enable ghost: %d %s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), []string{"bogus"}, opts, &out); rc != 2 {
		t.Fatal("usage")
	}
	out.Reset()
	if rc := CLI(context.Background(), []string{"uninstall", "--all", "--purge"}, opts, &out); rc != 0 || !strings.Contains(out.String(), "✔ example removed") {
		t.Fatalf("uninstall --all: %d %s", rc, out.String())
	}
	recs, _ = opts.Store.Records()
	if len(recs) != 0 {
		t.Fatal("records remain")
	}
	if _, err := os.Stat(r.paths.PluginDir("example")); err == nil {
		t.Fatal("dir remains")
	}
	out.Reset()
	if rc := CLI(context.Background(), []string{"uninstall", "--all"}, opts, &out); rc != 0 || !strings.Contains(out.String(), "no plugins installed") {
		t.Fatalf("empty uninstall: %d %s", rc, out.String())
	}
}
