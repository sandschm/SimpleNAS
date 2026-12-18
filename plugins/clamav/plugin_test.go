package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// ----- fakes

// fakeHost records the core API calls of the plugin and tracks which units
// run, like systemd would.
type fakeHost struct {
	mu        sync.Mutex
	shares    []pluginapi.ShareInfo
	mounts    []pluginapi.MountInfo
	schedules []pluginapi.ScheduleInfo
	installed []string
	units     map[string]string
	actions   []string
	active    map[string]bool
}

func (f *fakeHost) Shares(context.Context) ([]pluginapi.ShareInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginapi.ShareInfo(nil), f.shares...), nil
}
func (f *fakeHost) Mounts(context.Context) ([]pluginapi.MountInfo, error) { return f.mounts, nil }
func (f *fakeHost) InstallPackages(_ context.Context, pkgs ...string) (*pluginapi.PackagesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed = append(f.installed, pkgs...)
	return &pluginapi.PackagesResponse{Installed: pkgs}, nil
}
func (f *fakeHost) WriteUnit(_ context.Context, name, content string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.units == nil {
		f.units = map[string]string{}
	}
	f.units[name] = content
	return nil
}
func (f *fakeHost) UnitAction(_ context.Context, name, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, action+" "+name)
	if f.active == nil {
		f.active = map[string]bool{}
	}
	switch action {
	case "start", "restart":
		f.active[name] = true
	case "stop":
		f.active[name] = false
	}
	return nil
}
func (f *fakeHost) Schedules(context.Context) ([]pluginapi.ScheduleInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginapi.ScheduleInfo(nil), f.schedules...), nil
}
func (f *fakeHost) CreateSchedule(_ context.Context, req pluginapi.ScheduleRequest) (*pluginapi.ScheduleInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := pluginapi.ScheduleInfo{ID: fmt.Sprintf("s%d", len(f.schedules)+1), Name: req.Name, Kind: req.Kind, Cron: req.Cron, Enabled: true}
	f.schedules = append(f.schedules, s)
	return &s, nil
}
func (f *fakeHost) acted(want string) bool { return f.count(want) > 0 }
func (f *fakeHost) count(want string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.actions {
		if a == want {
			n++
		}
	}
	return n
}
func (f *fakeHost) isActive(unit string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active[unit]
}
func (f *fakeHost) setShares(s []pluginapi.ShareInfo) {
	f.mu.Lock()
	f.shares = s
	f.mu.Unlock()
}

// fakeClamd is a clamd stand-in on a Unix socket.
type fakeClamd struct {
	ln       net.Listener
	mu       sync.Mutex
	infected map[string]string // path → signature
	errors   map[string]string // path → error text
	version  string
	scans    []string
	delay    time.Duration
}

// freshClamVersion is what clamd reports with signatures a few hours old. A
// fixed date would turn "healthy" into "signatures too old" some days later.
func freshClamVersion() string {
	return "ClamAV 1.5.5/27845/" + time.Now().Add(-3*time.Hour).Format("Mon Jan _2 15:04:05 2006")
}

func startFakeClamd(t *testing.T, socket string) *fakeClamd {
	t.Helper()
	_ = os.MkdirAll(filepath.Dir(socket), 0o755)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen %s: %v", socket, err)
	}
	c := &fakeClamd{ln: ln, infected: map[string]string{}, errors: map[string]string{}, version: freshClamVersion()}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go c.serve(conn)
		}
	}()
	return c
}

func (c *fakeClamd) serve(conn net.Conn) {
	defer conn.Close()
	cmd, err := bufio.NewReader(conn).ReadString(0)
	if err != nil {
		return
	}
	cmd = strings.TrimSuffix(strings.TrimPrefix(cmd, "z"), "\x00")
	switch {
	case cmd == "PING":
		fmt.Fprint(conn, "PONG\x00")
	case cmd == "VERSION":
		c.mu.Lock()
		v := c.version
		c.mu.Unlock()
		fmt.Fprint(conn, v+"\x00")
	case cmd == "RELOAD" || cmd == "SHUTDOWN":
		fmt.Fprint(conn, "COMMAND UNAVAILABLE\x00")
	case strings.HasPrefix(cmd, "MULTISCAN "):
		root := strings.TrimPrefix(cmd, "MULTISCAN ")
		c.mu.Lock()
		c.scans = append(c.scans, root)
		delay := c.delay
		var replies []string
		for path, sig := range c.infected {
			if path == root || strings.HasPrefix(path, root+"/") {
				if _, err := os.Lstat(path); err == nil {
					replies = append(replies, path+": "+sig+" FOUND")
				}
			}
		}
		for path, msg := range c.errors {
			if path == root || strings.HasPrefix(path, root+"/") {
				replies = append(replies, path+": "+msg+" ERROR")
			}
		}
		c.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if len(replies) == 0 {
			replies = []string{root + ": OK"}
		}
		for _, r := range replies {
			if _, err := fmt.Fprint(conn, r+"\x00"); err != nil {
				return
			}
		}
	}
}

// fakeRunner stands in for the host commands the plugin runs: freshclam
// prints scripted lines and drops database files, systemctl answers from
// the fake host's unit states, version queries return fixed strings.
type fakeRunner struct {
	mu        sync.Mutex
	calls     []string
	freshclam []string
	failWith  error
	dbDir     string
	host      *fakeHost
	smbd      string // "smbd --version" output
	clamd     string // "clamd --version" output
	onaccPID  int
}

func (f *fakeRunner) run(ctx context.Context, onLine func(string), name string, args ...string) error {
	base := filepath.Base(name)
	f.mu.Lock()
	f.calls = append(f.calls, strings.TrimSpace(base+" "+strings.Join(args, " ")))
	lines, fail, dbDir, smbd, clamd, pid := f.freshclam, f.failWith, f.dbDir, f.smbd, f.clamd, f.onaccPID
	f.mu.Unlock()
	emit := func(s string) {
		if onLine != nil {
			onLine(s)
		}
	}
	switch {
	case base == "freshclam":
		for _, l := range lines {
			emit(l)
		}
		if fail != nil {
			return fail
		}
		if dbDir != "" {
			_ = os.WriteFile(filepath.Join(dbDir, "main.cvd"), []byte("x"), 0o644)
			_ = os.WriteFile(filepath.Join(dbDir, "daily.cld"), []byte("x"), 0o644)
		}
	case base == "smbd" && len(args) == 1 && args[0] == "--version":
		if smbd == "" {
			return errors.New("smbd not found")
		}
		emit(smbd)
	case base == "clamd" && len(args) == 1 && args[0] == "--version":
		emit(clamd)
	case base == "systemctl" && len(args) == 2 && args[0] == "is-active":
		if f.host.isActive(args[1]) {
			emit("active")
			return nil
		}
		emit("inactive")
		return errors.New("exit status 3")
	case base == "systemctl" && len(args) >= 1 && args[0] == "show":
		if f.host.isActive(args[len(args)-1]) {
			emit(strconv.Itoa(pid))
		} else {
			emit("0")
		}
	}
	return nil
}

func (f *fakeRunner) called(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

type testEnv struct {
	p      *plugin
	host   *fakeHost
	runner *fakeRunner
	clamd  *fakeClamd
	dir    string // scratch root
	share  string // a share directory with content
}

// newTestPlugin wires a plugin to temp paths, a fake core, a fake command
// runner and (optionally) a fake clamd. The socket lives in a short temp
// path because Unix socket paths are limited to ~100 bytes. Samba reports
// 4.19, so "auto" resolves to the Samba engine unless a test changes it.
func newTestPlugin(t *testing.T, withClamd bool) *testEnv {
	t.Helper()
	dir := t.TempDir()
	sockDir, err := os.MkdirTemp("", "cl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	mk := func(parts ...string) string {
		path := filepath.Join(append([]string{dir}, parts...)...)
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		return path
	}
	paths := hostPaths{
		FreshclamBin:  mk("bin", "freshclam"),
		ClamdBin:      mk("bin", "clamd"),
		ClamonaccBin:  mk("bin", "clamonacc"),
		SmbdBin:       mk("bin", "smbd"),
		ClamdConf:     mk("etc", "clamav", "simplenas-clamd.conf"),
		WatchList:     mk("etc", "clamav", "simplenas-onaccess.list"),
		Socket:        filepath.Join(sockDir, "clamd.ctl"),
		ClamdLog:      mk("log", "simplenas-clamd.log"),
		OnaccLog:      mk("log", "simplenas-clamonacc.log"),
		DBDir:         filepath.Join(dir, "db"),
		AAProfile:     mk("apparmor.d", "usr.sbin.clamd"),
		AALocal:       mk("apparmor.d", "local", "usr.sbin.clamd"),
		MountInfo:     mk("proc", "self", "mountinfo"),
		MemInfo:       mk("proc", "meminfo"),
		ProcDir:       filepath.Join(dir, "proc"),
		InotifyMax:    mk("proc", "sys", "fs", "inotify", "max_user_watches"),
		SysctlFile:    mk("etc", "sysctl.d", "60-simplenas-clamav.conf"),
		VFSModuleGlob: mk("samba", "vfs", "virusfilter.so"),
		Quarantine:    mk("data", "quarantine"),
	}
	_ = os.MkdirAll(paths.DBDir, 0o755)
	for _, f := range []string{paths.FreshclamBin, paths.ClamdBin, paths.ClamonaccBin, paths.SmbdBin, paths.AAProfile, paths.VFSModuleGlob} {
		if err := os.WriteFile(f, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(paths.MemInfo, []byte("MemTotal:       16349312 kB\nMemFree: 1 kB\n"), 0o644)
	_ = os.WriteFile(paths.InotifyMax, []byte("138782\n"), 0o644)
	_ = os.WriteFile(paths.MountInfo, []byte("29 1 179:2 / / rw,relatime shared:1 - ext4 /dev/mmcblk0p2 rw\n"), 0o644)
	_ = os.WriteFile(paths.AALocal, []byte("# Site-specific additions and overrides for usr.sbin.clamd.\n"), 0o644)
	share := filepath.Join(dir, "share")
	_ = os.MkdirAll(filepath.Join(share, "docs"), 0o755)
	_ = os.WriteFile(filepath.Join(share, "docs", "clean.txt"), []byte("ok"), 0o644)
	host := &fakeHost{shares: []pluginapi.ShareInfo{{ID: "sh1", Name: "Share", Path: share, Enabled: true, SMB: true}}}
	runner := &fakeRunner{dbDir: paths.DBDir, host: host, smbd: "Version 4.19.5-Ubuntu", clamd: freshClamVersion(), onaccPID: 4242}
	env := pluginsdk.Env{PluginID: pluginID, DataDir: filepath.Join(dir, "data"), Protocol: 1, CoreVersion: "v0.3.0", Locale: "en"}
	p := newPlugin(env, host, paths, runner.run)
	p.clamdWait = 300 * time.Millisecond
	te := &testEnv{p: p, host: host, runner: runner, dir: dir, share: share}
	if withClamd {
		te.clamd = startFakeClamd(t, paths.Socket)
	}
	return te
}

// useSamba424 makes the fake smbd report the version with the broken module.
func (te *testEnv) useSamba424() {
	te.runner.mu.Lock()
	te.runner.smbd = "Version 4.24.7-Ubuntu-4.24.7+dfsg-1ubuntu1"
	te.runner.mu.Unlock()
}

// protect switches on-access protection on for the test share.
func (te *testEnv) protect(action string) {
	te.host.mu.Lock()
	te.host.shares[0].Options = map[string]any{"on_access": true, "infected_action": action, "scan_on_close": true}
	te.host.mu.Unlock()
	te.p.statusMu.Lock()
	te.p.sharesAt = time.Time{}
	te.p.statusMu.Unlock()
}

// writeMarks fakes /proc/<pid>/fdinfo of clamonacc with fanotify marks on
// the given directories.
func (te *testEnv) writeMarks(t *testing.T, dirs ...string) {
	t.Helper()
	fdinfo := filepath.Join(te.p.paths.ProcDir, strconv.Itoa(te.runner.onaccPID), "fdinfo")
	_ = os.MkdirAll(fdinfo, 0o755)
	var b strings.Builder
	b.WriteString("pos:\t0\nflags:\t02\nfanotify flags:34 event-flags:20000\n")
	for _, d := range dirs {
		var st syscall.Stat_t
		if err := syscall.Stat(d, &st); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "fanotify ino:%x sdev:b300002 mflags:0 mask:8030000 ignored_mask:0 fhandle-bytes:8 fhandle-type:1 f_handle:00\n", st.Ino)
	}
	_ = os.WriteFile(filepath.Join(fdinfo, "4"), []byte(b.String()), 0o644)
	_ = os.WriteFile(filepath.Join(fdinfo, "5"), []byte("pos:\t0\ninotify wd:1 ino:1 sdev:1 mask:1\n"), 0o644)
}

func collectLog() (pluginsdk.Logf, *strings.Builder) {
	var sb strings.Builder
	var mu sync.Mutex
	return func(f string, a ...any) {
		mu.Lock()
		fmt.Fprintf(&sb, f+"\n", a...)
		mu.Unlock()
	}, &sb
}

// ----- manifest and settings

func TestManifestValid(t *testing.T) {
	data, _ := json.Marshal(manifest())
	m, err := pluginapi.ParseManifest(data)
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.ID != pluginID || len(m.Jobs) != 2 || len(m.ShareOptions) != 3 || m.UI.Mode != "iframe" || m.Requires.MinMemoryMB != 3072 {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	vals, err := pluginapi.ValidateValues(m.Settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := settingsFrom(vals); s != defaultSettings() {
		t.Fatalf("defaults differ: %+v vs %+v", s, defaultSettings())
	}
	s := settingsFrom(map[string]any{"on_access_engine": "fanotify", "scan_action": "report", "max_file_mb": float64(250), "scan_archives": false, "detect_pua": true, "exclude": "/srv/x", "block_on_error": true, "max_db_age_days": float64(7), "keep_runs": float64(10)})
	if s.Engine != engineFanotify || s.ScanAction != "report" || s.MaxFileMB != 250 || s.ScanArchives || !s.DetectPUA || s.Exclude != "/srv/x" || !s.BlockOnError || s.MaxDBAgeDays != 7 || s.KeepRuns != 10 {
		t.Fatalf("settingsFrom: %+v", s)
	}
	if _, err := pluginapi.ValidateValues(m.Settings, map[string]any{"max_file_mb": 5000}); err == nil {
		t.Fatal("max_file_mb above the ClamAV limit should be rejected")
	}
	if _, err := pluginapi.ValidateValues(m.Settings, map[string]any{"on_access_engine": "magic"}); err == nil {
		t.Fatal("unknown engine should be rejected")
	}
	for _, o := range m.ShareOptions {
		if o.Key == "on_access" && o.Default != false {
			t.Fatal("on-access protection must be opt-in")
		}
	}
}

// ----- rendering

func TestExcludeRegexes(t *testing.T) {
	got, err := excludeRegexes("/srv/data/iso images/\n\n# comment\n\\.iso$\n/srv/a.b\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`^/srv/data/iso[[:space:]]images(/|$)`, `\.iso$`, `^/srv/a\.b(/|$)`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
	if _, err := excludeRegexes("([unclosed"); err == nil {
		t.Fatal("invalid regex accepted")
	}
	if _, err := excludeRegexes(`/srv/"x"`); err == nil {
		t.Fatal("quotes accepted")
	}
}

func TestRenderClamdConf(t *testing.T) {
	paths := hostPaths{Socket: "/run/clamav/clamd.ctl", DBDir: "/var/lib/clamav", ClamdLog: "/var/log/clamav/simplenas-clamd.log", Quarantine: "/var/lib/simplenas/plugins/clamav/data/quarantine"}
	s := defaultSettings()
	s.Exclude = "/srv/skip"
	conf := renderClamdConf(paths, s, false, true)
	for _, want := range []string{
		"LocalSocket /run/clamav/clamd.ctl\n", "LocalSocketMode 666\n", "DatabaseDirectory /var/lib/clamav\n", "LogFile /var/log/clamav/simplenas-clamd.log\n",
		"ConcurrentDatabaseReload no\n", "ScanArchive yes\n", "DetectPUA no\n", "MaxFileSize 100M\n", "MaxScanSize 400M\n", "StreamMaxLength 100M\n",
		"FollowDirectorySymlinks no\n", "ExcludePath /\\.simplenas-quarantine(/|$)\n", "ExcludePath ^/var/lib/simplenas/plugins/clamav/data/quarantine(/|$)\n", "ExcludePath ^/srv/skip(/|$)\n",
		"EnableShutdownCommand no\n", "EnableReloadCommand no\n", "EnableVersionCommand yes\n",
		"OnAccessPrevention yes\n", "OnAccessExcludeUname clamav\n", "OnAccessExcludeRootUID yes\n", "OnAccessMaxFileSize 100M\n", "OnAccessDenyOnError no\n",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("clamd.conf misses %q", want)
		}
	}
	if strings.Contains(conf, "\nUser ") {
		t.Error("clamd must not drop privileges itself: systemd starts it as clamav with the capability")
	}
	s.MaxFileMB, s.ScanArchives, s.DetectPUA, s.BlockOnError = 2000, false, true, true
	conf = renderClamdConf(paths, s, true, false)
	for _, want := range []string{"MaxFileSize 2000M\n", "MaxScanSize 4000M\n", "ScanArchive no\n", "DetectPUA yes\n", "ConcurrentDatabaseReload yes\n", "OnAccessMaxFileSize 2000M\n", "OnAccessDenyOnError yes\n"} {
		if !strings.Contains(conf, want) {
			t.Errorf("clamd.conf misses %q", want)
		}
	}
	if strings.Contains(conf, "EnableShutdownCommand") {
		t.Error("ClamAV before 1.5 does not know the command switches and would refuse to start")
	}
}

func TestRenderUnits(t *testing.T) {
	paths := defaultPaths(pluginsdk.Env{DataDir: "/var/lib/simplenas/plugins/clamav/data"})
	unit := renderUnit(paths)
	for _, want := range []string{
		"ExecStart=/usr/sbin/clamd --foreground=true --config-file=/etc/clamav/simplenas-clamd.conf\n", "User=clamav\n", "RuntimeDirectory=clamav\n",
		"AmbientCapabilities=CAP_DAC_READ_SEARCH\n", "CapabilityBoundingSet=CAP_DAC_READ_SEARCH\n", "NoNewPrivileges=yes\n", "ProtectSystem=strict\n",
		"ReadWritePaths=/var/log/clamav\n", "Conflicts=clamav-daemon.service clamav-daemon.socket\n", "ConditionPathExistsGlob=/var/lib/clamav/main.{c[vl]d,inc}\n", "WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit misses %q", want)
		}
	}
	onacc := renderOnaccUnit(paths)
	for _, want := range []string{
		"ExecStart=/usr/sbin/clamonacc --foreground --wait --ping 90:2 --config-file=/etc/clamav/simplenas-clamd.conf --log=/var/log/clamav/simplenas-clamonacc.log --watch-list=/etc/clamav/simplenas-onaccess.list\n",
		"PartOf=" + unitName + "\n", "After=" + unitName + "\n", "CapabilityBoundingSet=CAP_SYS_ADMIN CAP_DAC_READ_SEARCH CAP_DAC_OVERRIDE\n", "NoNewPrivileges=yes\n",
	} {
		if !strings.Contains(onacc, want) {
			t.Errorf("clamonacc unit misses %q", want)
		}
	}
	if strings.Contains(onacc, "--fdpass") {
		t.Error("clamonacc must hand clamd the path, not a descriptor: clamd's log then names the file, and AppArmor cannot resolve descriptors from another mount namespace")
	}
}

func TestAppArmorBlock(t *testing.T) {
	if got := aaPath(`/srv/my "odd" [dir]*/`, "**"); got != `"/srv/my \"odd\" \[dir\]\*/**"` {
		t.Fatalf("aaPath: %s", got)
	}
	roots := scanRoots([]string{"/srv/data/share", "/media/simplenas/stick", "/opt/shares/x", "/", "", "relative", "/opt/shares/x/sub"})
	want := []string{"/data", "/export", "/home", "/media", "/mnt", "/opt/shares/x", "/srv"}
	if strings.Join(roots, " ") != strings.Join(want, " ") {
		t.Fatalf("roots %v", roots)
	}
	paths := hostPaths{ClamdConf: "/etc/clamav/simplenas-clamd.conf", Socket: "/run/clamav/clamd.ctl"}
	block := renderAppArmorBlock(paths, roots)
	for _, w := range []string{aaBegin + "\n", "capability dac_read_search,\n", `"/etc/clamav/simplenas-clamd.conf" r,` + "\n", `"/run/clamav/" rw,` + "\n", `"/srv/" r,` + "\n", `"/srv/**" r,` + "\n", `"/opt/shares/x/**" r,` + "\n", aaEnd + "\n"} {
		if !strings.Contains(block, w) {
			t.Errorf("block misses %q:\n%s", w, block)
		}
	}
	// merge keeps foreign lines, replaces the block, removes it again
	existing := "# local admin rule\n/opt/extra/** r,\n"
	merged := mergeManagedBlock(existing, block)
	if !strings.HasPrefix(merged, existing) || strings.Count(merged, aaBegin) != 1 {
		t.Fatalf("merge:\n%s", merged)
	}
	block2 := renderAppArmorBlock(paths, []string{"/srv"})
	merged2 := mergeManagedBlock(merged+"# trailing admin line\n", block2)
	if strings.Count(merged2, aaBegin) != 1 || strings.Contains(merged2, "/opt/shares/x") || !strings.Contains(merged2, "# trailing admin line\n") || !strings.Contains(merged2, existing) {
		t.Fatalf("re-merge:\n%s", merged2)
	}
	if got := mergeManagedBlock(merged, ""); got != existing {
		t.Fatalf("removal left %q", got)
	}
	if got := mergeManagedBlock("", block); got != block {
		t.Fatalf("merge into empty: %q", got)
	}
}

func TestMountHelpers(t *testing.T) {
	mi := []byte("29 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n" +
		"80 29 8:1 / /media/simplenas/stick rw - exfat /dev/sda1 rw\n" +
		"81 29 8:17 / /media/simplenas/my\\040disk rw - ext4 /dev/sdb1 rw\n" +
		"82 29 0:40 / /media/simplenas/stick2 rw - ext4 /dev/sdc1 rw\n")
	cases := map[string]string{
		"/srv/data/x":                        "/",
		"/media/simplenas/stick/share/a.txt": "/media/simplenas/stick",
		"/media/simplenas/stick":             "/media/simplenas/stick",
		"/media/simplenas/stick2/a":          "/media/simplenas/stick2",
		"/media/simplenas/my disk/a":         "/media/simplenas/my disk",
	}
	for path, want := range cases {
		if got := mountPointOf(mi, path); got != want {
			t.Errorf("mountPointOf(%s) = %s, want %s", path, got, want)
		}
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "meminfo")
	_ = os.WriteFile(f, []byte("MemTotal:        3884348 kB\n"), 0o644)
	if got := memTotalMB(f); got != 3793 {
		t.Fatalf("memTotalMB = %d", got)
	}
	if memTotalMB(filepath.Join(dir, "missing")) != 0 {
		t.Fatal("missing meminfo should be 0")
	}
}

// ----- clamd protocol

func TestParsers(t *testing.T) {
	if r := parseScanReply("/srv/a: b/eicar.com: Win.Test.EICAR_HDB-1 FOUND\x00"); r.Status != replyFound || r.Path != "/srv/a: b/eicar.com" || r.Detail != "Win.Test.EICAR_HDB-1" {
		t.Fatalf("found: %+v", r)
	}
	if r := parseScanReply("/srv/x: lstat() failed: No such file or directory. ERROR"); r.Status != replyError || r.Path != "/srv/x" || r.Detail != "lstat() failed: No such file or directory." {
		t.Fatalf("error: %+v", r)
	}
	if r := parseScanReply("Scan queue full ERROR"); r.Status != replyError || r.Path != "" {
		t.Fatalf("error without path: %+v", r)
	}
	if r := parseScanReply("/srv/data: OK"); r.Status != replyOK || r.Path != "/srv/data" {
		t.Fatalf("ok: %+v", r)
	}
	if r := parseScanReply("something else"); r.Status != "" || r.Detail != "something else" {
		t.Fatalf("unknown: %+v", r)
	}
	v := parseVersion("ClamAV 1.5.5/27845/Mon Dec  7 09:26:02 2026")
	if !v.Running || v.Engine != "1.5.5" || v.DBVersion != 27845 || v.DBTime.Day() != 7 || v.DBTime.Year() != 2026 || v.DBTime.Hour() != 9 {
		t.Fatalf("version: %+v", v)
	}
	if v := parseVersion("ClamAV 1.5.5"); v.Engine != "1.5.5" || v.DBVersion != 0 || !v.DBTime.IsZero() {
		t.Fatalf("version without db: %+v", v)
	}
	lf, ok := parseLogLine("Mon Dec 14 14:02:11 2026 -> /srv/data/share/sub dir/eicar.com: Eicar-Test-Signature FOUND")
	if !ok || lf.Path != "/srv/data/share/sub dir/eicar.com" || lf.Signature != "Eicar-Test-Signature" || lf.Time.Minute() != 2 {
		t.Fatalf("log line: %+v %v", lf, ok)
	}
	for _, other := range []string{"Mon Dec 14 14:02:11 2026 -> SelfCheck: Database status OK.", "Mon Dec 14 14:02:11 2026 -> /srv/x: OK", "Mon Dec 14 14:02:11 2026 -> fd[13]: Eicar-Test-Signature FOUND", ""} {
		if _, ok := parseLogLine(other); ok {
			t.Errorf("%q is not a detection with a path", other)
		}
	}
}

func TestClamdClient(t *testing.T) {
	te := newTestPlugin(t, true)
	ctx := context.Background()
	c := te.p.clamd
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := c.Version(ctx); err != nil || !strings.HasPrefix(v, "ClamAV 1.5.5/27845/") {
		t.Fatalf("version %q %v", v, err)
	}
	bad := filepath.Join(te.share, "docs", "eicar.com")
	_ = os.WriteFile(bad, []byte("test"), 0o644)
	te.clamd.infected[bad] = "Eicar-Test-Signature"
	te.clamd.errors[filepath.Join(te.share, "gone")] = "Can't open file or directory"
	var replies []scanReply
	if err := c.Scan(ctx, te.share, func(r scanReply) { replies = append(replies, r) }); err != nil {
		t.Fatal(err)
	}
	if len(replies) != 2 {
		t.Fatalf("replies %+v", replies)
	}
	replies = nil
	if err := c.Scan(ctx, filepath.Join(te.dir, "elsewhere"), func(r scanReply) { replies = append(replies, r) }); err != nil || len(replies) != 1 || replies[0].Status != replyOK {
		t.Fatalf("clean scan: %v %+v", err, replies)
	}
	// cancelling closes the connection
	te.clamd.mu.Lock()
	te.clamd.delay = 2 * time.Second
	te.clamd.mu.Unlock()
	cctx, cancel := context.WithCancel(ctx)
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	if err := c.Scan(cctx, te.share, func(scanReply) {}); !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		t.Fatalf("cancel: %v after %s", err, time.Since(start))
	}
	// status cache and parsing
	info := te.p.clamdStatus(ctx)
	if !info.Running || info.DBVersion != 27845 {
		t.Fatalf("status %+v", info)
	}
	down := newTestPlugin(t, false)
	if err := down.p.clamd.Ping(ctx); err == nil {
		t.Fatal("ping without clamd should fail")
	}
	if info := down.p.clamdStatus(ctx); info.Running || info.Error == "" {
		t.Fatalf("status without clamd: %+v", info)
	}
	if down.p.waitForClamd(ctx, 50*time.Millisecond) {
		t.Fatal("waitForClamd should time out")
	}
}
