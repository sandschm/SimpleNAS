package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"simplenas/internal/config"
)

// testManager wires a Manager to the fixture with every host path inside a
// temp directory.
func testManager(t *testing.T, f *fixture, current string, fr *fakeRunner) (*Manager, string) {
	t.Helper()
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	cfg := config.Default()
	cfg.Update = config.UpdateConfig{Source: "github", GitHubRepo: "owner/repo", Channel: "stable", Check: true}
	var src Source = NoneSource{}
	if f != nil {
		src = GitHubSource{Repo: "owner/repo", BaseURL: f.srv.URL}
	}
	clock := time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)
	m := New(cfg, stateDir, current, "arm64", src, fr, nil, func() time.Time { clock = clock.Add(time.Second); return clock })
	m.Binary = filepath.Join(base, "bin", "simplenas")
	m.ShareDir = filepath.Join(base, "share")
	return m, base
}

func TestDecide(t *testing.T) {
	cases := []struct {
		current, latest string
		breaking        bool
		available       bool
		kind            string
	}{
		{"v0.2.0", "v0.3.0", false, true, KindUpdate},
		{"v0.2.0", "v0.3.0", true, true, KindUpgrade},
		{"v0.3.0", "v0.3.0", false, false, ""},
		{"v0.4.0", "v0.3.0", false, false, ""},
		{"v0.9.0", "v1.0.0", false, true, KindUpgrade},
		{"v1.2.0", "v1.3.0", false, true, KindUpdate},
		{"dev", "v0.1.0", false, true, KindUpdate},
		{"5f77f0f", "v0.3.0", false, true, KindUpdate},
		{"5f77f0f", "v0.3.0", true, true, KindUpgrade},
		{"v0.2.0-4-gabcdef0", "v0.2.0", false, false, ""},
		{"v0.2.0-4-gabcdef0", "v0.2.1", false, true, KindUpdate},
		{"v0.3.0-rc.1", "v0.3.0", false, true, KindUpdate},
		{"v0.3.0", "garbage", false, false, ""},
	}
	for _, c := range cases {
		avail, kind := Decide(c.current, &Release{Version: c.latest, Breaking: c.breaking})
		if avail != c.available || kind != c.kind {
			t.Errorf("Decide(%s, %s, breaking=%v) = (%v,%q) want (%v,%q)", c.current, c.latest, c.breaking, avail, kind, c.available, c.kind)
		}
	}
	if avail, kind := Decide("v0.2.0", nil); avail || kind != "" {
		t.Fatal("nil release")
	}
}

func TestCheckAndView(t *testing.T) {
	f := newFixture(t)
	f.release(t, "v0.3.0", "Notes\n\nBreaking: yes\n", false)
	fr := &fakeRunner{}
	m, _ := testManager(t, f, "v0.2.0", fr)

	v := m.View(context.Background())
	if v.Latest != nil || v.Available || v.Kind != nil || v.CheckedAt != nil || v.Status.Phase != PhaseIdle || v.Status.Active || v.RollbackAvailable {
		t.Fatalf("initial view: %+v", v)
	}
	v, err := m.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.Latest == nil || v.Latest.Version != "v0.3.0" || !v.Latest.Breaking || v.Latest.Asset != "simplenas_v0.3.0_linux-arm64.tar.gz" {
		t.Fatalf("latest: %+v", v.Latest)
	}
	if !v.Available || v.Kind == nil || *v.Kind != KindUpgrade || v.CheckedAt == nil || v.CheckError != nil {
		t.Fatalf("view: %+v", v)
	}
	if v.Current != "v0.2.0" || v.Arch != "arm64" || v.Source != "github" || v.Repo != "owner/repo" || v.Channel != "stable" || !v.Check || v.AutoInstall {
		t.Fatalf("view header: %+v", v)
	}
	// JSON shape consumed by the frontend.
	raw, _ := json.Marshal(v)
	for _, key := range []string{`"current"`, `"arch"`, `"source"`, `"repo"`, `"channel"`, `"check"`, `"auto_install"`, `"checked_at"`, `"check_error":null`, `"latest":{`, `"available":true`, `"kind":"upgrade"`, `"status":{"phase":"idle","ok":null`, `"active":false`, `"log":"/var/log/simplenas-install.log"`, `"rollback_available":false`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("view JSON lacks %s: %s", key, raw)
		}
	}
	// Persisted: a fresh manager sees the last check.
	m2 := New(m.cfg, m.stateDir, "v0.2.0", "arm64", NoneSource{}, fr, nil, nil)
	if v2 := m2.View(context.Background()); v2.Latest == nil || v2.Latest.Version != "v0.3.0" || v2.CheckedAt == nil {
		t.Fatalf("persisted check: %+v", v2)
	}
	// A failing check keeps the release and reports the error.
	broken := New(m.cfg, m.stateDir, "v0.2.0", "arm64", GitHubSource{Repo: "owner/repo", BaseURL: "http://127.0.0.1:1"}, fr, nil, nil)
	v3, err := broken.Check(context.Background())
	if err == nil || v3.CheckError == nil || v3.Latest == nil {
		t.Fatalf("failed check: %+v %v", v3, err)
	}
	// Source none: no latest, no error.
	m.cfg.Update.Source = "none"
	v4, err := m.Check(context.Background())
	if err != nil || v4.Latest != nil || v4.Source != "none" {
		t.Fatalf("none: %+v %v", v4, err)
	}
	if err := m.Install(context.Background(), "", false); !errors.Is(err, ErrNoSource) {
		t.Fatalf("install with none: %v", err)
	}
}

func TestInstallLaunchesInstaller(t *testing.T) {
	f := newFixture(t)
	f.release(t, "v0.3.0", "plain update", false)
	fr := &fakeRunner{}
	m, _ := testManager(t, f, "v0.2.0", fr)
	var phases []Status
	m.statusHook = func(s Status) { phases = append(phases, s) }
	var statusAtLaunch Status
	fr.onRun = func(args []string) {
		if args[0] == "systemd-run" {
			statusAtLaunch, _ = ReadStatus(m.stateDir)
		}
	}

	if err := m.Install(context.Background(), "", false); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(m.stateDir, "update", "v0.3.0", "simplenas-v0.3.0")
	want := []string{
		"systemd-run", "--unit", "simplenas-update", "--collect", "--quiet",
		"-p", "StandardOutput=append:/var/log/simplenas-install.log",
		"-p", "StandardError=append:/var/log/simplenas-install.log",
		"/bin/bash", filepath.Join(root, "install.sh"), "--update", "-y",
		"--status-file", filepath.Join(m.stateDir, "update", "status.json"),
	}
	got := fr.find("systemd-run")
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv:\n got %q\nwant %q", got, want)
	}
	// Phases written before the hand-over.
	var seq []string
	for _, p := range phases {
		seq = append(seq, p.Phase)
		if p.From != "v0.2.0" || p.To != "v0.3.0" || p.Mode != "update" || p.Started == nil || p.Updated == nil || p.OK != nil || p.Log != DefaultLogPath {
			t.Errorf("status fields: %+v", p)
		}
	}
	if strings.Join(seq, ",") != "downloading,verifying,staging" {
		t.Fatalf("phases: %v", seq)
	}
	if phases[0].Started != phases[2].Started && !phases[0].Started.Equal(*phases[2].Started) {
		t.Fatal("started must stay fixed")
	}
	if statusAtLaunch.Phase != PhaseStaging {
		t.Fatalf("status file at launch: %+v", statusAtLaunch)
	}
	// Package files on disk and the rollback copy of install.sh.
	for _, p := range []string{filepath.Join(root, "install.sh"), filepath.Join(root, "simplenas"), filepath.Join(m.stateDir, "update", "v0.3.0", "simplenas_v0.3.0_linux-arm64.tar.gz"), filepath.Join(m.stateDir, "update", "v0.3.0", "SHA256SUMS"), filepath.Join(m.stateDir, "update", "current", "install.sh"), filepath.Join(m.stateDir, "update", "current", "simplenas.service")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if f.hits["releases"] != 1 {
		t.Fatalf("expected one release lookup, got %d", f.hits["releases"])
	}

	// Upgrade flag and explicit version.
	f.release(t, "v1.0.0", "Breaking: yes", false)
	fr2 := &fakeRunner{}
	m2, _ := testManager(t, f, "v0.3.0", fr2)
	if err := m2.Install(context.Background(), "v1.0.0", false); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("upgrade without flag: %v", err)
	}
	if fr2.find("systemd-run") != nil {
		t.Fatal("installer must not start for a refused upgrade")
	}
	if err := m2.Install(context.Background(), "v1.0.0", true); err != nil {
		t.Fatal(err)
	}
	got = fr2.find("systemd-run")
	if got[len(got)-4] != "--upgrade" {
		t.Fatalf("upgrade argv: %q", got)
	}
	if err := m2.Install(context.Background(), "v7.7.7", true); !errors.Is(err, ErrUnknownVersion) {
		t.Fatalf("unknown version: %v", err)
	}
}

func TestInstallFailures(t *testing.T) {
	f := newFixture(t)
	f.release(t, "v0.3.0", "", false)
	// Running unit blocks.
	fr := &fakeRunner{active: "active"}
	m, _ := testManager(t, f, "v0.2.0", fr)
	if err := m.Install(context.Background(), "", false); !errors.Is(err, ErrRunning) {
		t.Fatalf("active unit: %v", err)
	}
	if v := m.View(context.Background()); !v.Status.Active {
		t.Fatal("view must report active")
	}
	// Checksum mismatch ends in phase failed, nothing launched.
	f.corrupt("v0.3.0")
	fr = &fakeRunner{}
	m, _ = testManager(t, f, "v0.2.0", fr)
	err := m.Install(context.Background(), "", false)
	if !errors.Is(err, ErrChecksum) {
		t.Fatalf("corrupt package: %v", err)
	}
	st, _ := ReadStatus(m.stateDir)
	if st.Phase != PhaseFailed || st.OK == nil || *st.OK || !strings.Contains(st.Message, "checksum") {
		t.Fatalf("status after failure: %+v", st)
	}
	if fr.find("systemd-run") != nil {
		t.Fatal("must not launch after checksum failure")
	}
	// Missing asset for the architecture.
	f2 := newFixture(t)
	f2.release(t, "v0.3.0", "", false)
	m3, _ := testManager(t, f2, "v0.2.0", &fakeRunner{})
	m3.arch = "riscv64"
	if err := m3.Install(context.Background(), "", false); !errors.Is(err, ErrNoAsset) {
		t.Fatalf("no asset: %v", err)
	}
	// systemd-run failing is reported and recorded.
	f3 := newFixture(t)
	f3.release(t, "v0.3.0", "", false)
	fr4 := &fakeRunner{fail: errors.New("systemd-run: unit exists")}
	m4, _ := testManager(t, f3, "v0.2.0", fr4)
	if err := m4.Install(context.Background(), "", false); err == nil || !strings.Contains(err.Error(), "unit exists") {
		t.Fatalf("launch failure: %v", err)
	}
	st, _ = ReadStatus(m4.stateDir)
	if st.Phase != PhaseFailed {
		t.Fatalf("status: %+v", st)
	}
}

func TestInstallFile(t *testing.T) {
	fr := &fakeRunner{}
	m, base := testManager(t, nil, "v0.2.0", fr)
	pkg := packageFor(t, "v0.2.5")
	p := writeTemp(t, base, "upload.tar.gz", pkg)
	if err := m.InstallFile(context.Background(), p, sha([]byte("wrong")), false); !errors.Is(err, ErrChecksum) {
		t.Fatalf("bad sha: %v", err)
	}
	p = writeTemp(t, base, "upload.tar.gz", pkg)
	if err := m.InstallFile(context.Background(), p, sha(pkg), false); err != nil {
		t.Fatal(err)
	}
	got := fr.find("systemd-run")
	root := filepath.Join(m.stateDir, "update", "v0.2.5", "simplenas-v0.2.5")
	if got == nil || got[10] != filepath.Join(root, "install.sh") || got[11] != "--update" {
		t.Fatalf("argv: %q", got)
	}
	st, _ := ReadStatus(m.stateDir)
	if st.To != "v0.2.5" || st.Phase != PhaseStaging {
		t.Fatalf("status: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(m.stateDir, "update", "v0.2.5", "simplenas_v0.2.5_linux-arm64.tar.gz")); err != nil {
		t.Fatal("uploaded archive should be kept next to the tree")
	}
	// Major change needs upgrade.
	p = writeTemp(t, base, "big.tar.gz", packageFor(t, "v1.0.0"))
	if err := m.InstallFile(context.Background(), p, "", false); !errors.Is(err, ErrUpgradeRequired) {
		t.Fatalf("major change: %v", err)
	}
	// Garbage archive.
	p = writeTemp(t, base, "bad.tar.gz", tarGz(t, file("install.sh", "x")))
	if err := m.InstallFile(context.Background(), p, "", false); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("bad archive: %v", err)
	}
	// Package without install.sh.
	p = writeTemp(t, base, "noinst.tar.gz", tarGz(t, dir("simplenas-v0.2.6/"), file("simplenas-v0.2.6/VERSION", "v0.2.6")))
	if err := m.InstallFile(context.Background(), p, "", false); !errors.Is(err, ErrNoInstaller) {
		t.Fatalf("no installer: %v", err)
	}
}

func TestRollback(t *testing.T) {
	fr := &fakeRunner{}
	m, base := testManager(t, nil, "v0.3.0", fr)
	if m.RollbackAvailable() {
		t.Fatal("nothing to roll back yet")
	}
	if err := m.Rollback(context.Background()); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("rollback: %v", err)
	}
	// Previous binary and a backup named in last-backup.
	os.MkdirAll(filepath.Dir(m.Binary), 0o755)
	os.WriteFile(m.Binary+".prev", []byte("old"), 0o755)
	bk := writeTemp(t, base, "simplenas-backup-v0.2.0-20261214-010203.tar.gz", []byte("tar"))
	os.MkdirAll(m.updateDir(), 0o755)
	os.WriteFile(filepath.Join(m.updateDir(), LastBackupName), []byte(bk+"\n"), 0o644)
	if !m.RollbackAvailable() {
		t.Fatal("rollback should be available")
	}
	// No install.sh anywhere yet.
	if err := m.Rollback(context.Background()); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("no script: %v", err)
	}
	// Fallback: the copy install.sh leaves in the share dir.
	os.MkdirAll(m.ShareDir, 0o755)
	os.WriteFile(filepath.Join(m.ShareDir, "install.sh"), []byte("#!/bin/bash"), 0o755)
	if err := m.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := fr.find("systemd-run")
	want := []string{"systemd-run", "--unit", "simplenas-update", "--collect", "--quiet",
		"-p", "StandardOutput=append:/var/log/simplenas-install.log", "-p", "StandardError=append:/var/log/simplenas-install.log",
		"/bin/bash", filepath.Join(m.ShareDir, "install.sh"), "--rollback", "-y", "--status-file", StatusPath(m.stateDir)}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv:\n got %q\nwant %q", got, want)
	}
	// Preferred: the staged copy of the last update.
	os.MkdirAll(filepath.Join(m.updateDir(), CurrentDirName), 0o755)
	os.WriteFile(filepath.Join(m.updateDir(), CurrentDirName, "install.sh"), []byte("#!/bin/bash"), 0o755)
	fr.calls = nil
	if err := m.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fr.find("systemd-run"); got[10] != filepath.Join(m.updateDir(), CurrentDirName, "install.sh") {
		t.Fatalf("staged copy not preferred: %q", got)
	}
	// A missing backup file does not block the rollback (the binary alone is
	// restored, as after an update from a version without a backup command);
	// a missing previous binary does.
	os.Remove(bk)
	if !m.RollbackAvailable() {
		t.Fatal("rollback must only need the previous binary")
	}
	os.Remove(m.Binary + ".prev")
	if m.RollbackAvailable() {
		t.Fatal("rollback must need the previous binary")
	}
	if v := m.View(context.Background()); v.RollbackAvailable {
		t.Fatal("view rollback_available")
	}
}

func TestCheckJob(t *testing.T) {
	f := newFixture(t)
	f.release(t, "v0.3.0", "", false)
	fr := &fakeRunner{}
	m, _ := testManager(t, f, "v0.2.0", fr)
	kind, run := m.CheckJob()
	if kind.Kind != KindCheck || kind.Label["de"] == "" || kind.Label["en"] == "" || kind.Source != "core" {
		t.Fatalf("kind: %+v", kind)
	}
	var logs []string
	msg, err := run(context.Background(), nil, func(s string) { logs = append(logs, s) })
	if err != nil || msg != "update v0.3.0 available" {
		t.Fatalf("msg=%q err=%v", msg, err)
	}
	if fr.find("systemd-run") != nil {
		t.Fatal("must not install without auto_install")
	}
	m.cfg.Update.AutoInstall = true
	msg, err = run(context.Background(), nil, func(string) {})
	if err != nil || msg != "installing update v0.3.0" {
		t.Fatalf("auto: msg=%q err=%v", msg, err)
	}
	if fr.find("systemd-run") == nil {
		t.Fatal("auto_install should launch the installer")
	}
	// Upgrades are never auto-installed.
	f.release(t, "v2.0.0", "Breaking: yes", false)
	fr2 := &fakeRunner{}
	m2, _ := testManager(t, f, "v0.3.0", fr2)
	m2.cfg.Update.AutoInstall = true
	msg, err = m2.runCheck(context.Background())
	if err != nil || !strings.HasPrefix(msg, "upgrade v2.0.0 available") || fr2.find("systemd-run") != nil {
		t.Fatalf("upgrade: msg=%q err=%v", msg, err)
	}
	// Up to date.
	m3, _ := testManager(t, f, "v2.0.0", &fakeRunner{})
	if msg, err := m3.runCheck(context.Background()); err != nil || !strings.HasPrefix(msg, "up to date") {
		t.Fatalf("up to date: %q %v", msg, err)
	}
}

// runCheck runs the check job handler without params.
func (m *Manager) runCheck(ctx context.Context) (string, error) {
	_, run := m.CheckJob()
	return run(ctx, nil, func(string) {})
}

func TestHTTPRoutes(t *testing.T) {
	f := newFixture(t)
	f.release(t, "v0.3.0", "", false)
	f.release(t, "v1.0.0", "Breaking: yes", false)
	fr := &fakeRunner{}
	m, base := testManager(t, f, "v0.2.0", fr)
	mux := http.NewServeMux()
	wrapped := 0
	m.RegisterRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { wrapped++; return h })
	if wrapped != 5 {
		t.Fatalf("routes wrapped: %d", wrapped)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()
	do := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, v := do("GET", "/api/v1/system/update", "")
	if code != 200 || v["current"] != "v0.2.0" || v["latest"] != nil {
		t.Fatalf("GET: %d %v", code, v)
	}
	code, v = do("POST", "/api/v1/system/update/check", "")
	if code != 200 || v["latest"] == nil || v["kind"] != "upgrade" {
		t.Fatalf("check: %d %v", code, v)
	}
	code, v = do("POST", "/api/v1/system/update/install", `{"version":"v1.0.0","upgrade":false}`)
	if code != 409 || v["code"] != "upgrade_required" {
		t.Fatalf("install upgrade without flag: %d %v", code, v)
	}
	code, v = do("POST", "/api/v1/system/update/install", `{"version":"v1.0.0","upgrade":true}`)
	if code != 202 || v["status"].(map[string]any)["to"] != "v1.0.0" {
		t.Fatalf("install: %d %v", code, v)
	}
	code, _ = do("POST", "/api/v1/system/update/install", `{"version":"v1.0.0","bogus":1}`)
	if code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	code, v = do("POST", "/api/v1/system/update/rollback", "")
	if code != 409 || v["code"] != "no_rollback" {
		t.Fatalf("rollback: %d %v", code, v)
	}
	fr.active = "active"
	code, v = do("POST", "/api/v1/system/update/install", `{"version":"v1.0.0","upgrade":true}`)
	if code != 409 || v["code"] != "update_running" {
		t.Fatalf("install while running: %d %v", code, v)
	}
	fr.active = ""

	// Upload.
	pkg := packageFor(t, "v0.2.9")
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("sha256", sha(pkg))
	part, _ := mw.CreateFormFile("package", "simplenas_v0.2.9_linux-arm64.tar.gz")
	part.Write(pkg)
	mw.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/system/update/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 202 || !strings.Contains(string(raw), `"to":"v0.2.9"`) {
		t.Fatalf("upload: %d %s", resp.StatusCode, raw)
	}
	if _, err := os.Stat(filepath.Join(m.stateDir, "update", "v0.2.9", "simplenas-v0.2.9", "install.sh")); err != nil {
		t.Fatal(err)
	}
	// Upload without the package field.
	body.Reset()
	mw = multipart.NewWriter(&body)
	mw.WriteField("sha256", "x")
	mw.Close()
	req, _ = http.NewRequest("POST", srv.URL+"/api/v1/system/update/upload", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("upload without package: %d", resp.StatusCode)
	}
	_ = base
}

func TestCLI(t *testing.T) {
	f := newFixture(t)
	f.release(t, "v0.3.0", "- faster\n", false)
	fr := &fakeRunner{}
	m, _ := testManager(t, f, "v0.2.0", fr)
	var out bytes.Buffer
	if rc := m.CLI(context.Background(), nil, &out); rc != 2 {
		t.Fatalf("usage rc=%d", rc)
	}
	out.Reset()
	if rc := m.CLI(context.Background(), []string{"check"}, &out); rc != 0 || !strings.Contains(out.String(), "update available") || !strings.Contains(out.String(), "faster") {
		t.Fatalf("check rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := m.CLI(context.Background(), []string{"status"}, &out); rc != 0 || !strings.Contains(out.String(), "phase:    idle") {
		t.Fatalf("status rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := m.CLI(context.Background(), []string{"install"}, &out); rc != 0 || !strings.Contains(out.String(), "update to v0.3.0 started") {
		t.Fatalf("install rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := m.CLI(context.Background(), []string{"status"}, &out); rc != 0 || !strings.Contains(out.String(), "phase:    staging") || !strings.Contains(out.String(), "v0.2.0 -> v0.3.0") {
		t.Fatalf("status after install rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := m.CLI(context.Background(), []string{"rollback"}, &out); rc != 1 {
		t.Fatalf("rollback rc=%d out=%s", rc, out.String())
	}
	f.release(t, "v2.0.0", "Breaking: yes", false)
	m2, _ := testManager(t, f, "v0.3.0", &fakeRunner{})
	out.Reset()
	if rc := m2.CLI(context.Background(), []string{"install"}, &out); rc != 3 || !strings.Contains(out.String(), "--upgrade") {
		t.Fatalf("install upgrade rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := m2.CLI(context.Background(), []string{"install", "--upgrade"}, &out); rc != 0 {
		t.Fatalf("install --upgrade rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := m2.CLI(context.Background(), []string{"nope"}, &out); rc != 2 {
		t.Fatalf("unknown rc=%d", rc)
	}
}
