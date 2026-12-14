package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// ----- quarantine

func TestQuarantine(t *testing.T) {
	te := newTestPlugin(t, false)
	q := te.p.quar
	bad := filepath.Join(te.share, "docs", "bad.exe")
	_ = os.WriteFile(bad, []byte("payload"), 0o640)
	mtime := time.Date(2026, 11, 1, 10, 0, 0, 0, time.Local)
	_ = os.Chtimes(bad, mtime, mtime)

	item, err := q.Add(bad, "Win.Test.Sig", "Share", sourceOnAccess)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(bad); err == nil {
		t.Fatal("file should have left the share")
	}
	if item.Store != te.p.paths.Quarantine || item.Size != 7 || item.Name != "bad.exe" {
		t.Fatalf("item %+v", item)
	}
	if st, _ := os.Stat(te.p.paths.Quarantine); st.Mode().Perm() != 0o700 {
		t.Fatalf("quarantine mode %v", st.Mode().Perm())
	}
	stores := q.Stores(context.Background(), te.p)
	if len(stores) != 1 || stores[0] != te.p.paths.Quarantine {
		t.Fatalf("stores %v", stores)
	}
	list := q.List(stores)
	if len(list) != 1 || list[0].ID != item.ID || list[0].Original != bad || list[0].Signature != "Win.Test.Sig" || list[0].Source != sourceOnAccess || list[0].Share != "Share" {
		t.Fatalf("list %+v", list)
	}
	if _, err := q.Find(stores, "nope"); !errors.Is(err, errNotFound) {
		t.Fatalf("find missing: %v", err)
	}
	// restore refuses to overwrite, then puts the file back with its times
	_ = os.WriteFile(bad, []byte("new file with the same name"), 0o644)
	found, _ := q.Find(stores, item.ID)
	if err := q.Restore(found); !errors.Is(err, errConflict) {
		t.Fatalf("restore over existing file: %v", err)
	}
	_ = os.Remove(bad)
	if err := q.Restore(found); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(bad)
	if err != nil || st.Size() != 7 || st.Mode().Perm() != 0o640 || !st.ModTime().Equal(mtime) {
		t.Fatalf("restored file: %v %+v", err, st)
	}
	if len(q.List(stores)) != 0 {
		t.Fatal("item should be gone after restore")
	}
	// delete
	item2, _ := q.Add(bad, "Sig2", "", sourceScan)
	found2, _ := q.Find(stores, item2.ID)
	if err := q.Delete(found2); err != nil || len(q.List(stores)) != 0 {
		t.Fatalf("delete: %v", err)
	}
	// only regular files, and the folder must still exist for a restore
	if _, err := q.Add(filepath.Join(te.share, "docs"), "x", "", sourceScan); err == nil {
		t.Fatal("directories must not be quarantined")
	}
	sub := filepath.Join(te.share, "tmpdir")
	_ = os.MkdirAll(sub, 0o755)
	f := filepath.Join(sub, "f")
	_ = os.WriteFile(f, []byte("x"), 0o644)
	it3, _ := q.Add(f, "Sig", "", sourceScan)
	_ = os.RemoveAll(sub)
	found3, _ := q.Find(stores, it3.ID)
	if err := q.Restore(found3); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Fatalf("restore into a missing folder: %v", err)
	}

	// a file on another filesystem goes to that filesystem's own store
	mnt := filepath.Join(te.dir, "mnt")
	other := filepath.Join(mnt, "share2")
	_ = os.MkdirAll(other, 0o755)
	_ = os.WriteFile(te.p.paths.MountInfo, []byte("29 1 179:2 / / rw - ext4 /dev/root rw\n80 29 8:1 / "+mnt+" rw - ext4 /dev/sda1 rw\n"), 0o644)
	q.deviceOf = func(path string) (uint64, error) {
		if strings.HasPrefix(path, mnt) {
			return 2, nil
		}
		return 1, nil
	}
	if got := q.StoreFor(filepath.Join(te.share, "x")); got != te.p.paths.Quarantine {
		t.Fatalf("same filesystem should use the central store, got %s", got)
	}
	if got := q.StoreFor(filepath.Join(other, "a", "b")); got != filepath.Join(mnt, quarantineDirName) {
		t.Fatalf("other filesystem: %s", got)
	}
	far := filepath.Join(other, "far.exe")
	_ = os.WriteFile(far, []byte("x"), 0o644)
	it4, err := q.Add(far, "Sig", "Stick", sourceScan)
	if err != nil || it4.Store != filepath.Join(mnt, quarantineDirName) {
		t.Fatalf("add on other filesystem: %v %+v", err, it4)
	}
	te.host.mounts = []pluginapi.MountInfo{{ID: "m1", MountPoint: mnt, Mounted: true}}
	if stores := q.Stores(context.Background(), te.p); len(stores) != 2 || len(q.List(stores)) != 2 {
		t.Fatalf("stores %v", stores)
	}
}

// ----- detections and clamd log

func TestDetectionsAndLogTail(t *testing.T) {
	te := newTestPlugin(t, false)
	d := te.p.det
	now := time.Now()
	if !d.Add(detection{Time: now, Path: "/a", Signature: "S", Source: sourceScan, Action: actionQuarantined}) {
		t.Fatal("first add")
	}
	if !d.Recent("/a", "S", now.Add(20*time.Second)) || d.Recent("/a", "Other", now) || d.Recent("/a", "S", now.Add(2*time.Minute)) {
		t.Fatal("Recent")
	}
	if d.Add(detection{Time: now.Add(20 * time.Second), Path: "/a", Signature: "S", Source: sourceOnAccess, Action: actionBlocked}) {
		t.Fatal("same file and signature within a minute is one event")
	}
	if !d.Add(detection{Time: now.Add(2 * time.Minute), Path: "/a", Signature: "S", Source: sourceOnAccess, Action: actionBlocked}) {
		t.Fatal("later event should be recorded")
	}
	if got := d.List(0); len(got) != 2 || got[0].Action != actionBlocked || got[0].ID == "" {
		t.Fatalf("list %+v", got)
	}
	if len(d.Since(now.Add(time.Minute))) != 1 {
		t.Fatal("Since")
	}
	if again := newDetStore(d.path, 500); len(again.List(0)) != 2 {
		t.Fatal("detections not persisted")
	}
	small := newDetStore(filepath.Join(te.dir, "small.json"), 3)
	for i := 0; i < 5; i++ {
		small.Add(detection{Time: now.Add(time.Duration(i) * time.Hour), Path: "/p", Signature: "S"})
	}
	if len(small.List(0)) != 3 {
		t.Fatal("list should be capped")
	}
	d.Clear()
	if len(d.List(0)) != 0 {
		t.Fatal("clear")
	}

	// log tail: only complete lines, incremental, survives rotation
	logPath := te.p.paths.ClamdLog
	write := func(s string, flag int) {
		f, err := os.OpenFile(logPath, flag|os.O_CREATE|os.O_WRONLY, 0o640)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(s)
		f.Close()
	}
	_ = te.p.state.Update(func(s *state) { s.Installed = true })
	write("Mon Dec 14 14:00:00 2026 -> SelfCheck: Database status OK.\nMon Dec 14 14:02:11 2026 -> /outside/a: Sig FOUND\nMon Dec 14 14:02:12 2026 -> /outside/b: Sig FOU", os.O_TRUNC)
	if n := te.p.collectLogDetections(context.Background()); n != 1 {
		t.Fatalf("expected 1 detection, got %d", n)
	}
	if got := d.List(0); got[0].Path != "/outside/a" || got[0].Source != sourceOnAccess || got[0].Action != actionReported {
		t.Fatalf("detection outside the shares: %+v", got[0])
	}
	write("ND\n", os.O_APPEND)
	if n := te.p.collectLogDetections(context.Background()); n != 1 || d.List(0)[0].Path != "/outside/b" {
		t.Fatalf("the completed line should be read once, got %d", n)
	}
	if te.p.collectLogDetections(context.Background()) != 0 {
		t.Fatal("nothing new")
	}
	if st := te.p.state.Get(); st.LogOffset == 0 {
		t.Fatal("offset should be persisted")
	}
	_ = os.Remove(logPath)
	write("Mon Dec 14 15:00:00 2026 -> /outside/a: Other.Sig FOUND\n", os.O_TRUNC)
	if n := te.p.collectLogDetections(context.Background()); n != 1 {
		t.Fatalf("after rotation: %d", n)
	}
	te.p.tail = &logTail{path: logPath}
	if te.p.collectLogDetections(context.Background()) != 0 {
		t.Fatal("a fresh tailer must not replay the log")
	}
}

// TestOnAccessActions: both engines only deny access; the plugin reads the
// detection from clamd's log and does what the share asks for.
func TestOnAccessActions(t *testing.T) {
	te := newTestPlugin(t, false)
	p := te.p
	_ = p.state.Update(func(s *state) { s.Installed = true })
	ctx := context.Background()
	logLine := func(path, sig string) {
		f, _ := os.OpenFile(p.paths.ClamdLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
		_, _ = f.WriteString(time.Now().Format("Mon Jan _2 15:04:05 2006") + " -> " + path + ": " + sig + " FOUND\n")
		f.Close()
	}
	mk := func(name string) string {
		path := filepath.Join(te.share, "docs", name)
		_ = os.WriteFile(path, []byte("infected"), 0o644)
		return path
	}

	// quarantine (the default)
	te.protect("quarantine")
	a := mk("a.com")
	logLine(a, "Eicar-Test-Signature")
	logLine(a, "Eicar-Test-Signature") // the client retried: one event
	if n := p.collectLogDetections(ctx); n != 1 {
		t.Fatalf("detections added: %d", n)
	}
	if _, err := os.Lstat(a); err == nil {
		t.Fatal("file should be quarantined")
	}
	items := p.quar.List(p.quar.Stores(ctx, p))
	if len(items) != 1 || items[0].Original != a || items[0].Source != sourceOnAccess || items[0].Signature != "Eicar-Test-Signature" || items[0].Share != "Share" {
		t.Fatalf("quarantine %+v", items)
	}
	if d := p.det.List(0); len(d) != 1 || d[0].Action != actionQuarantined || d[0].Source != sourceOnAccess || d[0].Share != "Share" {
		t.Fatalf("detections %+v", d)
	}

	// restored (or uploaded again) and opened within the same minute: the
	// file is handled again and listed a second time
	_ = mk("a.com")
	logLine(a, "Eicar-Test-Signature")
	if n := p.collectLogDetections(ctx); n != 1 {
		t.Fatalf("repeat with the file present should be handled: %d", n)
	}
	if _, err := os.Lstat(a); err == nil || len(p.quar.List(p.quar.Stores(ctx, p))) != 2 || len(p.det.List(0)) != 2 {
		t.Fatalf("restored file not quarantined again: %d items, %d detections", len(p.quar.List(p.quar.Stores(ctx, p))), len(p.det.List(0)))
	}
	// a retry after the file is gone changes nothing
	logLine(a, "Eicar-Test-Signature")
	if n := p.collectLogDetections(ctx); n != 0 || len(p.det.List(0)) != 2 {
		t.Fatalf("retry without the file: %d", n)
	}

	// delete
	te.protect("delete")
	b := mk("b.com")
	logLine(b, "Sig.B")
	p.collectLogDetections(ctx)
	if _, err := os.Lstat(b); err == nil {
		t.Fatal("file should be deleted")
	}
	if d := p.det.List(0); d[0].Action != actionDeleted || d[0].Path != b {
		t.Fatalf("detection %+v", d[0])
	}

	// block only
	te.protect("nothing")
	c := mk("c.com")
	logLine(c, "Sig.C")
	p.collectLogDetections(ctx)
	if _, err := os.Lstat(c); err != nil {
		t.Fatal("block-only must leave the file")
	}
	if d := p.det.List(0); d[0].Action != actionBlocked {
		t.Fatalf("detection %+v", d[0])
	}

	// the file vanished before the plugin got to it
	te.protect("quarantine")
	logLine(filepath.Join(te.share, "docs", "gone.com"), "Sig.D")
	p.collectLogDetections(ctx)
	if d := p.det.List(0); d[0].Action != actionBlocked || d[0].Detail == "" {
		t.Fatalf("vanished file: %+v", d[0])
	}

	// a share without on-access protection is only reported (admin ran clamdscan)
	te.host.mu.Lock()
	te.host.shares[0].Options = map[string]any{"on_access": false}
	te.host.mu.Unlock()
	p.statusMu.Lock()
	p.sharesAt = time.Time{}
	p.statusMu.Unlock()
	e := mk("e.com")
	logLine(e, "Sig.E")
	p.collectLogDetections(ctx)
	if _, err := os.Lstat(e); err != nil {
		t.Fatal("unprotected share: file must stay")
	}
	if d := p.det.List(0); d[0].Action != actionReported || d[0].Share != "Share" {
		t.Fatalf("detection %+v", d[0])
	}
}

// ----- engines

func TestEngineSelection(t *testing.T) {
	ctx := context.Background()
	te := newTestPlugin(t, false)
	if te.p.engine(ctx) != engineSamba || !te.p.sambaModuleWorks(ctx) {
		t.Fatal("Samba 4.19 with the module: Samba engine")
	}
	for _, c := range []struct {
		smbd, want string
	}{
		{"Version 4.22.6-Debian", engineSamba},
		{"Version 4.23.4", engineFanotify},
		{"Version 4.24.7-Ubuntu-4.24.7+dfsg-1ubuntu1", engineFanotify},
		{"", engineFanotify}, // unknown version: the failure would be silent
	} {
		x := newTestPlugin(t, false)
		x.runner.smbd = c.smbd
		if got := x.p.engine(ctx); got != c.want {
			t.Errorf("smbd %q: engine %s, want %s", c.smbd, got, c.want)
		}
	}
	noModule := newTestPlugin(t, false)
	_ = os.Remove(noModule.p.paths.VFSModuleGlob)
	if noModule.p.engine(ctx) != engineFanotify {
		t.Fatal("without the module: fanotify")
	}
	forced := newTestPlugin(t, false)
	forced.useSamba424()
	forced.p.settings.Engine = engineSamba
	if forced.p.engine(ctx) != engineSamba || forced.p.sambaModuleWorks(ctx) {
		t.Fatal("a forced engine is respected even where it cannot work")
	}
	forced.p.settings.Engine = engineFanotify
	if forced.p.engine(ctx) != engineFanotify {
		t.Fatal("forced fanotify")
	}
}

func TestWalkDirsAndMarks(t *testing.T) {
	te := newTestPlugin(t, false)
	for _, d := range []string{"a/b/c", "a/x", quarantineDirName + "/items/1", "docs/deep"} {
		_ = os.MkdirAll(filepath.Join(te.share, d), 0o755)
	}
	_ = os.Symlink(filepath.Join(te.dir, "bin"), filepath.Join(te.share, "link"))
	dirs, inodes, truncated := walkDirs([]string{te.share, filepath.Join(te.share, "a")}, 100)
	want := []string{te.share, te.share + "/a", te.share + "/a/b", te.share + "/a/b/c", te.share + "/a/x", te.share + "/docs", te.share + "/docs/deep"}
	if strings.Join(dirs, "\n") != strings.Join(want, "\n") || len(inodes) != len(want) || truncated {
		t.Fatalf("dirs %v (truncated %v)", dirs, truncated)
	}
	if d, _, tr := walkDirs([]string{te.share}, 3); len(d) != 3 || !tr {
		t.Fatalf("limit: %v %v", d, tr)
	}
	te.writeMarks(t, te.share, te.share+"/a")
	marks, err := fanotifyMarks(te.p.paths.ProcDir, te.runner.onaccPID)
	if err != nil || len(marks) != 2 {
		t.Fatalf("marks %v %v", marks, err)
	}
	if _, err := fanotifyMarks(te.p.paths.ProcDir, 1); err == nil {
		t.Fatal("missing process should be an error")
	}
}

func TestSyncAndAuditOnAccess(t *testing.T) {
	te := newTestPlugin(t, true)
	te.useSamba424()
	p := te.p
	ctx := context.Background()
	logf, sb := collectLog()
	_ = p.state.Update(func(s *state) { s.Installed = true })
	_ = os.MkdirAll(filepath.Join(te.share, "docs", "deep"), 0o755)

	// nothing protected: nothing runs
	if err := p.syncOnAccess(ctx, logf, false); err != nil || len(te.host.actions) != 0 {
		t.Fatalf("no protected share: %v %v", err, te.host.actions)
	}
	// protect the share: the list names every directory and clamonacc starts
	te.protect("quarantine")
	if err := p.syncOnAccess(ctx, logf, false); err != nil {
		t.Fatal(err)
	}
	list, _ := os.ReadFile(p.paths.WatchList)
	if string(list) != te.share+"\n"+te.share+"/docs\n"+te.share+"/docs/deep\n" {
		t.Fatalf("watch list:\n%s", list)
	}
	if !te.host.acted("enable "+onaccUnit) || te.host.count("restart "+onaccUnit) != 1 || !te.host.isActive(onaccUnit) {
		t.Fatalf("actions %v", te.host.actions)
	}
	if st := p.state.Get(); st.OnAccessRoots != te.share || st.OnAccessDirs != 3 {
		t.Fatalf("state %+v", st)
	}
	// unchanged: no restart; forced or stopped: restart
	_ = p.syncOnAccess(ctx, logf, false)
	if te.host.count("restart "+onaccUnit) != 1 {
		t.Fatal("unchanged state must not restart clamonacc")
	}
	_ = p.syncOnAccess(ctx, logf, true)
	if te.host.count("restart "+onaccUnit) != 2 {
		t.Fatal("force should restart")
	}

	// audit: all marked → fine
	te.writeMarks(t, te.share, te.share+"/docs", te.share+"/docs/deep")
	if n := p.auditOnAccess(ctx, logf); n != 0 || te.host.count("restart "+onaccUnit) != 2 {
		t.Fatalf("complete marks: %d", n)
	}
	// a tree moved in: unmarked directories → list rebuilt, clamonacc restarted
	_ = os.MkdirAll(filepath.Join(te.share, "moved", "in"), 0o755)
	if n := p.auditOnAccess(ctx, logf); n != 2 || te.host.count("restart "+onaccUnit) != 3 {
		t.Fatalf("missing marks: %d restarts=%d", n, te.host.count("restart "+onaccUnit))
	}
	if list, _ := os.ReadFile(p.paths.WatchList); !strings.Contains(string(list), te.share+"/moved/in\n") {
		t.Fatalf("list not rebuilt:\n%s", list)
	}
	// restarting does not help (say, the inotify limit): give up after three tries and report it
	for i := 0; i < 5; i++ {
		p.auditOnAccess(ctx, logf)
	}
	if te.host.count("restart "+onaccUnit) != 5 || p.state.Get().AuditMisses != 3 {
		t.Fatalf("restarts=%d misses=%d", te.host.count("restart "+onaccUnit), p.state.Get().AuditMisses)
	}
	oa := p.onAccess(ctx, true)
	if oa.Working || oa.Unwatched != 2 || !strings.Contains(oa.Problem, "2 folders are not watched") {
		t.Fatalf("status %+v", oa)
	}
	if h := p.Health(ctx); h.Status != pluginapi.HealthError || !strings.Contains(h.Message, "No on-access protection") {
		t.Fatalf("health %+v", h)
	}
	// marks complete again → counters reset
	te.writeMarks(t, te.share, te.share+"/docs", te.share+"/docs/deep", te.share+"/moved", te.share+"/moved/in")
	if n := p.auditOnAccess(ctx, logf); n != 0 || p.state.Get().AuditMisses != 0 || p.state.Get().UnwatchedDirs != 0 || !p.onAccess(ctx, true).Working {
		t.Fatalf("recovered: %d %+v", n, p.state.Get())
	}
	// clamonacc died: the audit starts it again
	te.host.mu.Lock()
	te.host.active[onaccUnit] = false
	te.host.mu.Unlock()
	if oa := p.onAccess(ctx, true); oa.Working || !strings.Contains(oa.Problem, "clamonacc") {
		t.Fatalf("stopped scanner: %+v", oa)
	}
	p.auditOnAccess(ctx, logf)
	if !te.host.isActive(onaccUnit) {
		t.Fatal("audit should restart a stopped scanner")
	}

	// many directories: the inotify limit is raised first
	_ = os.WriteFile(p.paths.InotifyMax, []byte("4\n"), 0o644)
	_ = p.syncOnAccess(ctx, logf, true)
	if data, _ := os.ReadFile(p.paths.SysctlFile); !strings.Contains(string(data), "fs.inotify.max_user_watches = 524288") || te.runner.called("sysctl -p "+p.paths.SysctlFile) != 1 {
		t.Fatalf("sysctl file %q calls %v", data, te.runner.calls)
	}

	// protection switched off: clamonacc stops and the list goes away
	te.host.mu.Lock()
	te.host.shares[0].Options = map[string]any{"on_access": false}
	te.host.mu.Unlock()
	if err := p.syncOnAccess(ctx, logf, false); err != nil {
		t.Fatal(err)
	}
	if te.host.isActive(onaccUnit) || !te.host.acted("disable "+onaccUnit) || p.state.Get().OnAccessRoots != "" {
		t.Fatalf("not stopped: %v", te.host.actions)
	}
	if _, err := os.Stat(p.paths.WatchList); err == nil {
		t.Fatal("watch list should be removed")
	}
	if !strings.Contains(sb.String(), "on-access scanner stopped") {
		t.Fatalf("log:\n%s", sb.String())
	}
	// the Samba engine never starts clamonacc
	te.protect("quarantine")
	p.mu.Lock()
	p.settings.Engine = engineSamba
	p.mu.Unlock()
	before := te.host.count("restart " + onaccUnit)
	_ = p.syncOnAccess(ctx, logf, true)
	if te.host.count("restart "+onaccUnit) != before {
		t.Fatal("Samba engine must not run clamonacc")
	}
}

// ----- scans

func TestScanQuarantinesAndReports(t *testing.T) {
	te := newTestPlugin(t, true)
	ctx := context.Background()
	bad := filepath.Join(te.share, "docs", "eicar.com")
	_ = os.WriteFile(bad, []byte("test"), 0o644)
	te.clamd.infected[bad] = "Eicar-Test-Signature"
	te.clamd.errors[filepath.Join(te.share, "docs", "locked")] = "Can't open file or directory"

	run, err := te.p.ops.RunSync(ctx, opScan, scanRequest{}, "schedule")
	if err != nil {
		t.Fatal(err)
	}
	if run.OK == nil || !*run.OK || run.Infected != 1 || run.Quarantined != 1 || run.Errors != 1 || run.Target != "all shares" {
		t.Fatalf("run %+v", run)
	}
	if run.Message != "1 folder(s) scanned, 1 detection(s), 1 quarantined, 1 error(s)" {
		t.Fatalf("message %q", run.Message)
	}
	log := strings.Join(run.LogLines(), "\n")
	for _, want := range []string{"scanning " + te.share, "FOUND " + bad + ": Eicar-Test-Signature → quarantine", "error: " + filepath.Join(te.share, "docs", "locked")} {
		if !strings.Contains(log, want) {
			t.Errorf("log misses %q:\n%s", want, log)
		}
	}
	if _, err := os.Lstat(bad); err == nil {
		t.Fatal("infected file should be in quarantine")
	}
	dets := te.p.det.List(0)
	if len(dets) != 1 || dets[0].Action != actionQuarantined || dets[0].Source != sourceScan || dets[0].Share != "Share" {
		t.Fatalf("detections %+v", dets)
	}
	items := te.p.quar.List(te.p.quar.Stores(ctx, te.p))
	if len(items) != 1 || items[0].Original != bad || items[0].Source != sourceScan {
		t.Fatalf("quarantine %+v", items)
	}
	// report-only mode leaves the file
	_ = os.WriteFile(bad, []byte("test"), 0o644)
	te.p.mu.Lock()
	te.p.settings.ScanAction = "report"
	te.p.mu.Unlock()
	te.p.det.Clear()
	run, _ = te.p.ops.RunSync(ctx, opScan, scanRequest{ShareID: "sh1"}, "manual")
	if !*run.OK || run.Infected != 1 || run.Quarantined != 0 || run.Target != "share Share" {
		t.Fatalf("report run %+v", run)
	}
	if _, err := os.Lstat(bad); err != nil {
		t.Fatal("report-only must not move the file")
	}
	if d := te.p.det.List(0); len(d) != 1 || d[0].Action != actionReported {
		t.Fatalf("detections %+v", d)
	}
	hist := te.p.ops.History()
	if len(hist) != 2 || hist[0].ID != run.ID || hist[0].Log != nil || te.p.ops.GetRun(run.ID) == nil || len(te.p.ops.GetRun(run.ID).Log) == 0 {
		t.Fatalf("history %+v", hist)
	}
	if last := te.p.ops.LastRun(opScan); last == nil || last.ID != run.ID || te.p.ops.LastRun(opUpdate) != nil {
		t.Fatal("LastRun")
	}
}

func TestScanTargets(t *testing.T) {
	te := newTestPlugin(t, true)
	ctx := context.Background()
	nested := filepath.Join(te.share, "docs")
	other := filepath.Join(te.dir, "other")
	_ = os.MkdirAll(other, 0o755)
	te.host.shares = append(te.host.shares,
		pluginapi.ShareInfo{ID: "sh2", Name: "Nested", Path: nested, Enabled: true},
		pluginapi.ShareInfo{ID: "sh3", Name: "Other", Path: other, Enabled: true},
		pluginapi.ShareInfo{ID: "sh4", Name: "Off", Path: filepath.Join(te.dir, "off"), Enabled: false})
	dirs, label, err := te.p.resolveTargets(ctx, scanRequest{})
	if err != nil || label != "all shares" || len(dirs) != 2 || dirs[0].Path != other || dirs[1].Path != te.share {
		t.Fatalf("all shares: %v %s %+v", err, label, dirs)
	}
	dirs, label, err = te.p.resolveTargets(ctx, scanRequest{ShareID: "sh2"})
	if err != nil || len(dirs) != 1 || dirs[0].Path != nested || label != "share Nested" {
		t.Fatalf("one share: %v %+v", err, dirs)
	}
	var fe *pluginapi.FieldError
	if _, _, err := te.p.resolveTargets(ctx, scanRequest{ShareID: "nope"}); !errors.As(err, &fe) || fe.Field != "share" {
		t.Fatalf("unknown share: %v", err)
	}
	dirs, _, err = te.p.resolveTargets(ctx, scanRequest{Path: nested + "/"})
	if err != nil || dirs[0].Path != nested || dirs[0].Share != "Nested" {
		t.Fatalf("path inside a share: %v %+v", err, dirs)
	}
	for _, bad := range []string{"/etc", "relative", filepath.Join(te.share, "missing")} {
		if _, _, err := te.p.resolveTargets(ctx, scanRequest{Path: bad}); !errors.As(err, &fe) || fe.Field != "path" {
			t.Errorf("path %q should be refused: %v", bad, err)
		}
	}
	// unmounted drive and missing directory are skipped, not fatal
	te.host.mounts = []pluginapi.MountInfo{{ID: "m", MountPoint: other, Mounted: false}}
	_ = os.RemoveAll(nested)
	te.host.shares[1].Path = filepath.Join(te.dir, "vanished")
	run, _ := te.p.ops.RunSync(ctx, opScan, scanRequest{}, "manual")
	if !*run.OK || run.Errors != 2 || !strings.HasPrefix(run.Message, "1 folder(s) scanned, nothing found") {
		t.Fatalf("skips: %+v", run)
	}
	if len(te.clamd.scans) != 1 || te.clamd.scans[0] != te.share {
		t.Fatalf("clamd scanned %v", te.clamd.scans)
	}
	te.host.setShares(nil)
	run, _ = te.p.ops.RunSync(ctx, opScan, scanRequest{}, "manual")
	if !*run.OK || run.Message != "No shares to scan" {
		t.Fatalf("no shares: %+v", run)
	}
}

func TestScanFailuresAndCancel(t *testing.T) {
	down := newTestPlugin(t, false)
	run, err := down.p.ops.RunSync(context.Background(), opScan, scanRequest{}, "manual")
	if err != nil || *run.OK || !strings.HasPrefix(run.Message, "clamd is not running") {
		t.Fatalf("scan without clamd: %v %+v", err, run)
	}

	te := newTestPlugin(t, true)
	te.clamd.delay = 3 * time.Second
	started, err := te.p.ops.Start(opScan, scanRequest{}, "manual")
	if err != nil || started.OK != nil {
		t.Fatalf("start: %v %+v", err, started)
	}
	if _, err := te.p.ops.Start(opScan, scanRequest{}, "manual"); !errors.Is(err, errBusy) {
		t.Fatalf("second scan: %v", err)
	}
	if _, err := te.p.ops.RunSync(context.Background(), opScan, scanRequest{}, "schedule"); err == nil {
		t.Fatal("scheduled scan while one runs should be refused")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !te.p.ops.ScanCovers(filepath.Join(te.share, "docs", "x")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !te.p.ops.ScanCovers(filepath.Join(te.share, "docs", "x")) || te.p.ops.ScanCovers("/elsewhere/x") {
		t.Fatal("ScanCovers")
	}
	if !te.p.ops.Cancel(opScan) {
		t.Fatal("cancel")
	}
	for te.p.ops.Running(opScan) != nil && time.Now().Before(deadline.Add(3*time.Second)) {
		time.Sleep(20 * time.Millisecond)
	}
	last := te.p.ops.LastRun(opScan)
	if last == nil || *last.OK || !strings.HasPrefix(last.Message, "cancelled") {
		t.Fatalf("cancelled run: %+v", last)
	}
	if te.p.ops.Cancel(opScan) {
		t.Fatal("cancel without a running scan")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	run, _ = te.p.ops.RunSync(ctx, opScan, scanRequest{}, "schedule")
	if *run.OK || !(strings.HasPrefix(run.Message, "time limit reached") || strings.HasPrefix(run.Message, "cancelled")) {
		t.Fatalf("timeout run: %+v", run)
	}
}

// ----- signature updates

func TestUpdate(t *testing.T) {
	te := newTestPlugin(t, true)
	ctx := context.Background()
	// the lines as freshclam prints them with LogTime (Ubuntu's default)
	te.runner.freshclam = []string{
		"Mon Dec 14 14:00:00 2026 -> ClamAV update process started at Mon Dec 14 14:00:00 2026",
		"Mon Dec 14 14:00:02 2026 -> daily.cld updated (version: 27846, sigs: 2078300, f-level: 90, builder: raynman)",
		"Mon Dec 14 14:00:02 2026 -> main.cvd database is up-to-date (version: 62, sigs: 6647427, f-level: 90, builder: sigmgr)",
		"WARNING: Mon Dec 14 14:00:02 2026 -> Clamd was NOT notified: The RELOAD command is disabled. Consider enabling it in the clamd configuration!",
	}
	run, err := te.p.ops.RunSync(ctx, opUpdate, scanRequest{}, "schedule")
	if err != nil || !*run.OK || run.Message != "Updated: daily 27846" {
		t.Fatalf("update: %v %+v", err, run)
	}
	if te.host.count("reload "+unitName) != 1 {
		t.Fatalf("clamd should reload through its unit: %v", te.host.actions)
	}
	log := strings.Join(run.LogLines(), "\n")
	if strings.Contains(log, "NOT notified") || strings.Contains(log, "2026 ->") || !strings.Contains(log, "daily.cld updated (version: 27846") {
		t.Fatalf("log should be cleaned up:\n%s", log)
	}
	if te.runner.called("freshclam --stdout") != 1 {
		t.Fatalf("calls %v", te.runner.calls)
	}
	// freshclam notified clamd itself, or nothing changed: no reload
	te.runner.freshclam = []string{"daily.cld updated (version: 27847, sigs: 1, f-level: 90, builder: x)", "Clamd successfully notified about the update."}
	run, _ = te.p.ops.RunSync(ctx, opUpdate, scanRequest{}, "manual")
	if !*run.OK || te.host.count("reload "+unitName) != 1 {
		t.Fatalf("no second reload expected: %+v", run)
	}
	te.runner.freshclam = []string{"daily.cld database is up-to-date (version: 27847, sigs: 1, f-level: 90, builder: x)", "main.cvd database is up-to-date (version: 62, sigs: 1, f-level: 90, builder: x)"}
	run, _ = te.p.ops.RunSync(ctx, opUpdate, scanRequest{}, "manual")
	if !*run.OK || run.Message != "Signatures are up to date (daily 27847, main 62)" || te.host.count("reload "+unitName) != 1 {
		t.Fatalf("up to date: %+v", run)
	}
	te.runner.freshclam = []string{"ERROR: Mon Dec 14 14:00:02 2026 -> Can't download daily.cvd from https://database.clamav.net/daily.cvd"}
	te.runner.failWith = errors.New("exit status 58")
	run, _ = te.p.ops.RunSync(ctx, opUpdate, scanRequest{}, "manual")
	if *run.OK || run.Message != "freshclam failed: ERROR: Can't download daily.cvd from https://database.clamav.net/daily.cvd" {
		t.Fatalf("failure: %+v", run)
	}

	// first signatures while clamd is down: the unit is started
	down := newTestPlugin(t, false)
	down.runner.freshclam = []string{"daily.cvd updated (version: 27846, sigs: 1, f-level: 90, builder: x)", "main.cvd updated (version: 62, sigs: 1, f-level: 90, builder: x)"}
	run, _ = down.p.ops.RunSync(ctx, opUpdate, scanRequest{}, "schedule")
	if !*run.OK || run.Message != "Updated: daily 27846, main 62" || !down.host.acted("start "+unitName) {
		t.Fatalf("first update: %+v actions=%v", run, down.host.actions)
	}
	_ = os.Remove(down.p.paths.FreshclamBin)
	run, _ = down.p.ops.RunSync(ctx, opUpdate, scanRequest{}, "schedule")
	if *run.OK || run.Message != "freshclam is not installed" {
		t.Fatalf("missing freshclam: %+v", run)
	}
}

// ----- lifecycle and share hook

func TestInstallShareConfigUninstall(t *testing.T) {
	te := newTestPlugin(t, true)
	ctx := context.Background()
	p := te.p
	logf, sb := collectLog()
	share := te.host.shares[0]

	// before the install hook the share hook stays silent and settings touch nothing
	if lines, err := p.ShareConfig(ctx, share, map[string]any{"on_access": true}); err != nil || lines != nil {
		t.Fatalf("share hook before install: %v %v", lines, err)
	}
	if err := p.ApplySettings(ctx, map[string]any{"exclude": "(["}); err == nil {
		t.Fatal("broken exclusion should be rejected")
	}
	if err := p.ApplySettings(ctx, map[string]any{"max_file_mb": float64(50)}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.paths.ClamdConf); err == nil {
		t.Fatal("settings before the install hook must not write host files")
	}

	te.runner.freshclam = []string{"daily.cvd updated (version: 27845, sigs: 1, f-level: 90, builder: x)"}
	if err := p.Install(ctx, logf); err != nil {
		t.Fatalf("install: %v\n%s", err, sb.String())
	}
	if strings.Join(te.host.installed, " ") != "clamav-daemon clamav-freshclam" {
		t.Fatalf("packages %v", te.host.installed)
	}
	for _, want := range []string{"stop clamav-daemon.socket", "disable clamav-daemon.service", "stop clamav-freshclam.service", "disable clamav-freshclam-once.timer", "enable " + unitName, "restart " + unitName} {
		if !te.host.acted(want) {
			t.Errorf("unit action %q missing: %v", want, te.host.actions)
		}
	}
	conf, _ := os.ReadFile(p.paths.ClamdConf)
	if !strings.Contains(string(conf), "MaxFileSize 50M") || !strings.Contains(string(conf), "ConcurrentDatabaseReload yes") || !strings.Contains(string(conf), "EnableShutdownCommand no") {
		t.Fatalf("clamd.conf:\n%s", conf)
	}
	local, _ := os.ReadFile(p.paths.AALocal)
	if !strings.HasPrefix(string(local), "# Site-specific additions") || !strings.Contains(string(local), aaBegin) || !strings.Contains(string(local), aaPath(te.share+"/", "**")+" r,") {
		t.Fatalf("AppArmor local:\n%s", local)
	}
	if te.runner.called("apparmor_parser -r -T -W "+p.paths.AAProfile) != 1 || te.runner.called("freshclam --stdout") != 1 {
		t.Fatalf("commands %v", te.runner.calls)
	}
	if !strings.Contains(te.host.units[unitName], "AmbientCapabilities=CAP_DAC_READ_SEARCH") || !strings.Contains(te.host.units[onaccUnit], "clamonacc") {
		t.Fatal("units not written")
	}
	if len(te.host.schedules) != 2 || te.host.schedules[0].Kind != jobUpdate || te.host.schedules[1].Kind != jobScan {
		t.Fatalf("schedules %+v", te.host.schedules)
	}
	if st := p.state.Get(); !st.Installed || !st.DefaultSchedules {
		t.Fatalf("state %+v", st)
	}
	for _, want := range []string{"clamd 1.5.5 is running, signatures 27845", "on-access engine: samba (Samba 4.19"} {
		if !strings.Contains(sb.String(), want) {
			t.Fatalf("install log misses %q:\n%s", want, sb.String())
		}
	}
	if te.host.acted("restart " + onaccUnit) {
		t.Fatal("the Samba engine does not run clamonacc")
	}

	// a second run (plugin update) changes nothing and offers no schedules again
	te.host.schedules = nil
	if err := p.Install(ctx, logf); err != nil {
		t.Fatal(err)
	}
	if len(te.host.schedules) != 0 || te.runner.called("apparmor_parser") != 1 || te.runner.called("freshclam") != 1 {
		t.Fatalf("second install not idempotent: schedules=%d calls=%v", len(te.host.schedules), te.runner.calls)
	}

	// share hook (Samba engine): Samba only blocks, the plugin handles the file
	if lines, _ := p.ShareConfig(ctx, share, map[string]any{"on_access": false}); lines != nil {
		t.Fatal("share without on-access gets no lines")
	}
	lines, err := p.ShareConfig(ctx, share, map[string]any{"on_access": true, "infected_action": "quarantine"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"vfs objects = virusfilter", "virusfilter:scanner = clamav", "virusfilter:socket path = " + p.paths.Socket, "virusfilter:scan on open = yes", "virusfilter:scan on close = yes",
		"virusfilter:max file size = 52428800", "virusfilter:block access on error = no", "virusfilter:infected file action = nothing"} {
		if !strings.Contains(joined, want) {
			t.Errorf("share lines miss %q:\n%s", want, joined)
		}
	}
	if ok, rejected := sanitizeForTest(lines); len(rejected) != 0 || len(ok) != len(lines) {
		t.Fatalf("the core would reject %v", rejected)
	}
	lines, _ = p.ShareConfig(ctx, share, map[string]any{"on_access": true, "scan_on_close": false})
	if !strings.Contains(strings.Join(lines, "\n"), "virusfilter:scan on close = no") {
		t.Fatal("scan_on_close off")
	}
	// without the Samba module the share must not name it
	_ = os.Remove(p.paths.VFSModuleGlob)
	if lines, _ := p.ShareConfig(ctx, share, map[string]any{"on_access": true}); lines != nil {
		t.Fatal("no lines without virusfilter.so")
	}
	_ = os.WriteFile(p.paths.VFSModuleGlob, []byte("x"), 0o755)

	// settings change after installation rewrites the config and restarts clamd
	if err := p.ApplySettings(ctx, map[string]any{"max_file_mb": float64(200), "block_on_error": true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c, _ := os.ReadFile(p.paths.ClamdConf); strings.Contains(string(c), "MaxFileSize 200M") && te.host.count("restart "+unitName) >= 3 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c, _ := os.ReadFile(p.paths.ClamdConf); !strings.Contains(string(c), "MaxFileSize 200M") || !strings.Contains(string(c), "OnAccessDenyOnError yes") || te.host.count("restart "+unitName) < 3 {
		t.Fatalf("settings not applied: %v", te.host.actions)
	}
	// switching to the fanotify engine with a protected share starts clamonacc; the share hook goes quiet
	te.protect("quarantine")
	if err := p.ApplySettings(ctx, map[string]any{"max_file_mb": float64(200), "block_on_error": true, "on_access_engine": "fanotify"}); err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline.Add(3*time.Second)) && !te.host.isActive(onaccUnit) {
		time.Sleep(10 * time.Millisecond)
	}
	if !te.host.isActive(onaccUnit) {
		t.Fatalf("clamonacc not started: %v", te.host.actions)
	}
	if lines, _ := p.ShareConfig(ctx, share, map[string]any{"on_access": true}); lines != nil {
		t.Fatal("fanotify engine: Samba gets no lines")
	}
	// a new share path reaches the AppArmor rules through the event
	extra := filepath.Join(te.dir, "newshare")
	_ = os.MkdirAll(extra, 0o755)
	te.host.mu.Lock()
	te.host.shares = append(te.host.shares, pluginapi.ShareInfo{ID: "sh9", Name: "New", Path: extra, Enabled: true, SMB: true, Options: map[string]any{"on_access": true}})
	te.host.mu.Unlock()
	if err := p.HandleEvent(ctx, pluginapi.Event{Type: pluginapi.EventShareChanged}); err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline.Add(6 * time.Second)) {
		l, _ := os.ReadFile(p.paths.AALocal)
		w, _ := os.ReadFile(p.paths.WatchList)
		if strings.Contains(string(l), aaPath(extra+"/", "**")) && strings.Contains(string(w), extra+"\n") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if l, _ := os.ReadFile(p.paths.AALocal); !strings.Contains(string(l), aaPath(extra+"/", "**")) || te.runner.called("apparmor_parser") != 2 {
		t.Fatalf("AppArmor rules not refreshed: calls=%v", te.runner.calls)
	}
	if w, _ := os.ReadFile(p.paths.WatchList); !strings.Contains(string(w), extra+"\n") {
		t.Fatalf("watch list not refreshed:\n%s", w)
	}

	// uninstall without purge keeps the quarantine
	bad := filepath.Join(te.share, "docs", "bad")
	_ = os.WriteFile(bad, []byte("x"), 0o644)
	if _, err := p.quar.Add(bad, "Sig", "Share", sourceScan); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(p.paths.ClamdLog, []byte("x\n"), 0o640)
	_ = os.WriteFile(p.paths.OnaccLog, []byte("x\n"), 0o640)
	p.applyMu.Lock() // let background applies finish
	p.applyMu.Unlock()
	if err := p.Uninstall(ctx, false, logf); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p.paths.ClamdConf, p.paths.WatchList} {
		if _, err := os.Stat(f); err == nil {
			t.Fatalf("%s should be removed", f)
		}
	}
	if l, _ := os.ReadFile(p.paths.AALocal); strings.Contains(string(l), aaBegin) || !strings.HasPrefix(string(l), "# Site-specific additions") {
		t.Fatalf("AppArmor block should be gone, foreign lines kept:\n%s", l)
	}
	if te.host.isActive(unitName) || te.host.isActive(onaccUnit) || p.state.Get().Installed || p.state.Get().OnAccessRoots != "" {
		t.Fatalf("units not stopped or state not reset: %+v", p.state.Get())
	}
	if _, err := os.Stat(p.paths.Quarantine); err != nil {
		t.Fatal("quarantine must survive an uninstall without purge")
	}
	if err := p.Uninstall(ctx, true, logf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.paths.Quarantine); err == nil {
		t.Fatal("purge should remove the quarantine")
	}
	for _, f := range []string{p.paths.ClamdLog, p.paths.OnaccLog} {
		if _, err := os.Stat(f); err == nil {
			t.Fatalf("purge should remove %s", f)
		}
	}
}

// sanitizeForTest mirrors the core's fragment filter closely enough to
// catch lines it would drop: lower-case keys of letters, digits, blanks,
// colons, underscores and dashes, one "=" and no control characters.
func sanitizeForTest(lines []string) (ok, rejected []string) {
	for _, l := range lines {
		key, _, found := strings.Cut(l, "=")
		key = strings.TrimSpace(key)
		good := found && key != "" && !strings.ContainsAny(l, "\x00\n\r\t") && len(l) <= 512
		for _, r := range key {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == ' ' || r == ':' || r == '_' || r == '-') {
				good = false
			}
		}
		if good {
			ok = append(ok, l)
		} else {
			rejected = append(rejected, l)
		}
	}
	return ok, rejected
}

func TestInstallOnBrokenSambaAndOffline(t *testing.T) {
	// Samba 4.24: the engine is fanotify; a protected share gets clamonacc right away
	te := newTestPlugin(t, true)
	te.useSamba424()
	te.protect("quarantine")
	logf, sb := collectLog()
	if err := te.p.Install(context.Background(), logf); err != nil {
		t.Fatalf("install: %v\n%s", err, sb.String())
	}
	if !strings.Contains(sb.String(), "on-access engine: fanotify (Samba 4.24") || !te.host.isActive(onaccUnit) {
		t.Fatalf("log:\n%s\nactions %v", sb.String(), te.host.actions)
	}
	if lines, _ := te.p.ShareConfig(context.Background(), te.host.shares[0], te.host.shares[0].Options); lines != nil {
		t.Fatal("Samba must not get virusfilter lines it cannot use")
	}

	// offline: the install completes and health says what is missing
	off := newTestPlugin(t, false)
	off.runner.failWith = errors.New("exit status 58")
	off.runner.freshclam = []string{"ERROR: Can't download main.cvd"}
	logf, sb = collectLog()
	if err := off.p.Install(context.Background(), logf); err != nil {
		t.Fatalf("an offline install should still complete: %v", err)
	}
	if !strings.Contains(sb.String(), "signature download failed") || !off.p.state.Get().Installed {
		t.Fatalf("log:\n%s", sb.String())
	}
	h := off.p.Health(context.Background())
	if h.Status != pluginapi.HealthDegraded || !strings.Contains(h.Message, "signatures are missing") {
		t.Fatalf("health %+v", h)
	}
}

func TestHealth(t *testing.T) {
	te := newTestPlugin(t, true)
	ctx := context.Background()
	p := te.p
	if h := p.Health(ctx); h.Status != pluginapi.HealthDegraded {
		t.Fatalf("before install: %+v", h)
	}
	_ = p.state.Update(func(s *state) { s.Installed = true })
	te.clamd.version = "ClamAV 1.5.5/27845/" + time.Now().Add(-2*time.Hour).Format("Mon Jan _2 15:04:05 2006")
	te.protect("quarantine")
	h := p.Health(ctx)
	if h.Status != pluginapi.HealthOK || !strings.Contains(h.Message, "1 share(s) protected on access, signatures 27845") || h.Details["protected_shares"] != 1 || h.Details["on_access_engine"] != engineSamba {
		t.Fatalf("healthy: %+v", h)
	}
	// detections: removed ones are a note, remaining ones degrade
	p.det.Add(detection{Time: time.Now(), Path: "/a", Signature: "S", Action: actionQuarantined})
	if h := p.Health(ctx); h.Status != pluginapi.HealthOK || !strings.Contains(h.Message, "1 detection(s) in 24 h") {
		t.Fatalf("with a handled detection: %+v", h)
	}
	p.det.Add(detection{Time: time.Now(), Path: "/b", Signature: "S", Action: actionBlocked})
	if h := p.Health(ctx); h.Status != pluginapi.HealthDegraded || !strings.Contains(h.Message, "1 infected file(s)") {
		t.Fatalf("with a remaining infected file: %+v", h)
	}
	p.det.Clear()
	// old signatures
	te.clamd.version = "ClamAV 1.5.5/27000/" + time.Now().Add(-5*24*time.Hour).Format("Mon Jan _2 15:04:05 2006")
	p.forgetStatus()
	if h := p.Health(ctx); h.Status != pluginapi.HealthDegraded || !strings.Contains(h.Message, "5 days old") {
		t.Fatalf("old signatures: %+v", h)
	}
	te.clamd.version = "ClamAV 1.5.5/27845/" + time.Now().Format("Mon Jan _2 15:04:05 2006")
	p.forgetStatus()

	// the Samba engine forced on a Samba that cannot reach clamd: files pass unchecked, say so
	broken := newTestPlugin(t, true)
	broken.useSamba424()
	_ = broken.p.state.Update(func(s *state) { s.Installed = true })
	broken.p.settings.Engine = engineSamba
	broken.protect("quarantine")
	if h := broken.p.Health(ctx); h.Status != pluginapi.HealthError || !strings.Contains(h.Message, "Samba 4.24 cannot reach clamd") {
		t.Fatalf("forced Samba engine on 4.24: %+v", h)
	}
	// fanotify engine without clamonacc running
	broken.p.settings.Engine = engineAuto
	if h := broken.p.Health(ctx); h.Status != pluginapi.HealthError || !strings.Contains(h.Message, "clamonacc") {
		t.Fatalf("fanotify without clamonacc: %+v", h)
	}
	_ = broken.host.UnitAction(ctx, onaccUnit, "start")
	if h := broken.p.Health(ctx); h.Status != pluginapi.HealthOK || h.Details["on_access_engine"] != engineFanotify {
		t.Fatalf("fanotify running: %+v", h)
	}

	// clamd down: degraded, with protected shares an error
	down := newTestPlugin(t, false)
	_ = down.p.state.Update(func(s *state) { s.Installed = true })
	_ = os.WriteFile(filepath.Join(down.p.paths.DBDir, "main.cvd"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(down.p.paths.DBDir, "daily.cvd"), []byte("x"), 0o644)
	if h := down.p.Health(ctx); h.Status != pluginapi.HealthDegraded || h.Message != "clamd is not running" {
		t.Fatalf("clamd down, nothing protected: %+v", h)
	}
	down.protect("quarantine")
	if h := down.p.Health(ctx); h.Status != pluginapi.HealthError || !strings.Contains(h.Message, "1 share(s) without on-access protection") {
		t.Fatalf("clamd down with protected share: %+v", h)
	}
}

func TestDashboardTile(t *testing.T) {
	te := newTestPlugin(t, true)
	ctx := context.Background()
	p := te.p
	// before the install hook: only the reason, no figures
	tile := p.Dashboard(ctx)
	if tile.Status != pluginapi.HealthDegraded || len(tile.Items) != 0 || tile.Message.Get("de") == "" {
		t.Fatalf("before install: %+v", tile)
	}
	_ = p.state.Update(func(s *state) { s.Installed = true })
	te.clamd.version = "ClamAV 1.5.5/27845/" + time.Now().Add(-7*time.Hour).Format("Mon Jan _2 15:04:05 2006")
	te.protect("quarantine")
	p.det.Add(detection{Time: time.Now(), Path: "/a", Signature: "S", Action: actionQuarantined})
	bad := filepath.Join(te.share, "docs", "bad")
	_ = os.WriteFile(bad, []byte("x"), 0o644)
	if _, err := p.quar.Add(bad, "S", "Share", sourceScan); err != nil {
		t.Fatal(err)
	}
	tile = p.Dashboard(ctx)
	if tile.Status != pluginapi.HealthOK || len(tile.Message) != 0 || len(tile.Items) != 5 {
		t.Fatalf("tile: %+v", tile)
	}
	want := []struct{ label, value, detail, status, icon string }{
		{"Scanner", "läuft", "ClamAV 1.5.5", "ok", "shield-check"},
		{"Signaturen", "27845", "vor 7 Std.", "ok", "database"},
		{"Freigaben mit Zugriffsschutz", "1 / 1", "über das Samba-Modul", "ok", "lock"},
		{"Funde in 24 h", "1", "", "warn", "bug"},
		{"In Quarantäne", "1", "Datei(en)", "warn", "archive"},
	}
	for i, w := range want {
		it := tile.Items[i]
		if it.Label.Get("de") != w.label || it.Value.Get("de") != w.value || it.Detail.Get("de") != w.detail || it.Status != w.status || it.Icon != w.icon {
			t.Errorf("item %d: %+v, want %+v", i, it, w)
		}
	}
	if tile.Items[1].Detail.Get("en") != "7 h ago" || tile.Items[0].Value.Get("en") != "running" {
		t.Errorf("English texts: %+v", tile.Items[:2])
	}
	// the protocol endpoint serves it
	rec := httptest.NewRecorder()
	pluginsdk.Handler(p, p.env).ServeHTTP(rec, httptest.NewRequest("GET", "/v1/dashboard", nil))
	var got pluginapi.DashboardTile
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || len(got.Items) != 5 {
		t.Fatalf("endpoint: %d %s", rec.Code, rec.Body.String())
	}
	if !manifest().UI.Dashboard {
		t.Fatal("the manifest must announce the tile")
	}
	// old signatures and a stopped scanner show in the figures
	te.clamd.version = "ClamAV 1.5.5/27000/" + time.Now().Add(-5*24*time.Hour).Format("Mon Jan _2 15:04:05 2006")
	p.forgetStatus()
	tile = p.Dashboard(ctx)
	if tile.Status != pluginapi.HealthDegraded || tile.Items[1].Status != "warn" || tile.Items[1].Detail.Get("de") != "veraltet: 5 Tage alt" || tile.Message.Get("de") == "" {
		t.Fatalf("old signatures: %+v", tile)
	}
	down := newTestPlugin(t, false)
	_ = down.p.state.Update(func(s *state) { s.Installed = true })
	tile = down.p.Dashboard(ctx)
	if tile.Items[0].Status != "error" || tile.Items[0].Value.Get("en") != "stopped" || tile.Items[2].Status != "" || tile.Items[2].Value.Get("en") != "0 / 1" {
		t.Fatalf("scanner down: %+v", tile.Items)
	}
}

// ----- protocol and API

func apiCall(t *testing.T, h http.Handler, method, path string, body any, admin bool) (int, map[string]any) {
	t.Helper()
	rd := strings.NewReader("")
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, "/v1/api"+path, rd)
	if admin {
		req.Header.Set(pluginapi.HeaderAdmin, "true")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

func TestJobsAndAPI(t *testing.T) {
	te := newTestPlugin(t, true)
	p := te.p
	_ = p.state.Update(func(s *state) { s.Installed = true })
	h := pluginsdk.Handler(p, p.env)
	bad := filepath.Join(te.share, "docs", "eicar.com")
	_ = os.WriteFile(bad, []byte("test"), 0o644)
	te.clamd.infected[bad] = "Eicar-Test-Signature"

	// scheduled jobs through the plugin protocol
	body, _ := json.Marshal(pluginapi.JobRunRequest{Kind: jobScan, Params: map[string]any{"share": "sh1", "path": ""}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/jobs/run", strings.NewReader(string(body))))
	var resp pluginapi.JobRunResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK || resp.Message != "1 folder(s) scanned, 1 detection(s), 1 quarantined" || !strings.Contains(resp.Log, "FOUND "+bad) {
		t.Fatalf("scan job: %+v", resp)
	}
	te.runner.freshclam = []string{"daily.cld database is up-to-date (version: 27845, sigs: 1, f-level: 90, builder: x)"}
	body, _ = json.Marshal(pluginapi.JobRunRequest{Kind: jobUpdate})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/jobs/run", strings.NewReader(string(body))))
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK || !strings.HasPrefix(resp.Message, "Signatures are up to date") {
		t.Fatalf("update job: %+v", resp)
	}
	body, _ = json.Marshal(pluginapi.JobRunRequest{Kind: jobScan, Params: map[string]any{"path": "/etc"}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/jobs/run", strings.NewReader(string(body))))
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.OK || !strings.Contains(resp.Message, "outside the allowed areas") {
		t.Fatalf("scan job with a forbidden path: %+v", resp)
	}

	// own API
	if code, out := apiCall(t, h, "GET", "/status", nil, false); code != 403 || out["code"] != "admin_required" {
		t.Fatalf("non-admin: %d %v", code, out)
	}
	code, out := apiCall(t, h, "GET", "/status", nil, true)
	oa, _ := out["on_access"].(map[string]any)
	if code != 200 || out["installed"] != true || out["clamd"].(map[string]any)["running"] != true || out["quarantine"] != float64(1) || out["detections_24h"] != float64(1) || len(out["shares"].([]any)) != 1 || out["last_scan"] == nil ||
		oa["engine"] != engineSamba || oa["engine_setting"] != engineAuto || oa["samba_version"] != "4.19" || oa["working"] != true {
		t.Fatalf("status: %d %v", code, out)
	}
	code, out = apiCall(t, h, "GET", "/detections", nil, true)
	if code != 200 || len(out["detections"].([]any)) != 1 || out["detections"].([]any)[0].(map[string]any)["action"] != actionQuarantined {
		t.Fatalf("detections: %d %v", code, out)
	}
	code, out = apiCall(t, h, "GET", "/quarantine", nil, true)
	items := out["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["source"] != sourceScan {
		t.Fatalf("quarantine: %d %v", code, out)
	}
	id := items[0].(map[string]any)["id"].(string)
	_ = os.WriteFile(bad, []byte("other"), 0o644)
	if code, out := apiCall(t, h, "POST", "/quarantine/"+id+"/restore", nil, true); code != 409 || out["code"] != "exists" {
		t.Fatalf("restore conflict: %d %v", code, out)
	}
	_ = os.Remove(bad)
	if code, out := apiCall(t, h, "POST", "/quarantine/"+id+"/restore", nil, true); code != 200 || out["restored"] != bad {
		t.Fatalf("restore: %d %v", code, out)
	}
	if code, _ := apiCall(t, h, "POST", "/quarantine/"+id+"/restore", nil, true); code != 404 {
		t.Fatalf("restore twice: %d", code)
	}
	// manual scan in the background, runs list and detail
	code, out = apiCall(t, h, "POST", "/scan", scanRequest{ShareID: "sh1"}, true)
	if code != 202 || out["run"].(map[string]any)["trigger"] != "manual" {
		t.Fatalf("scan: %d %v", code, out)
	}
	deadline := time.Now().Add(3 * time.Second)
	for p.ops.Running(opScan) != nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	code, out = apiCall(t, h, "GET", "/runs", nil, true)
	runs := out["runs"].([]any)
	if code != 200 || len(runs) != 4 || runs[0].(map[string]any)["kind"] != opScan || runs[0].(map[string]any)["log"] != nil {
		t.Fatalf("runs: %d %v", code, out)
	}
	rid := runs[0].(map[string]any)["id"].(string)
	if code, out := apiCall(t, h, "GET", "/runs/"+rid, nil, true); code != 200 || len(out["run"].(map[string]any)["log"].([]any)) == 0 {
		t.Fatalf("run detail: %d %v", code, out)
	}
	if code, _ := apiCall(t, h, "GET", "/runs/nope", nil, true); code != 404 {
		t.Fatal("unknown run")
	}
	if code, out := apiCall(t, h, "POST", "/scan", scanRequest{Path: "/etc"}, true); code != 400 || out["field"] != "path" {
		t.Fatalf("scan with a forbidden path: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "POST", "/scan/cancel", nil, true); code != 409 || out["code"] != "not_running" {
		t.Fatalf("cancel idle: %d %v", code, out)
	}
	if code, _ := apiCall(t, h, "POST", "/update", nil, true); code != 202 {
		t.Fatalf("update: %d", code)
	}
	for p.ops.Running(opUpdate) != nil && time.Now().Before(deadline.Add(3*time.Second)) {
		time.Sleep(20 * time.Millisecond)
	}
	code, out = apiCall(t, h, "GET", "/quarantine", nil, true)
	items = out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("second scan should have quarantined the restored file again: %v", out)
	}
	if code, _ := apiCall(t, h, "DELETE", "/quarantine/"+items[0].(map[string]any)["id"].(string), nil, true); code != 204 {
		t.Fatalf("delete item: %d", code)
	}
	_ = os.WriteFile(bad, []byte("test"), 0o644)
	_, _ = p.quar.Add(bad, "Sig", "", sourceScan)
	if code, out := apiCall(t, h, "DELETE", "/quarantine", nil, true); code != 200 || out["deleted"] != float64(1) {
		t.Fatalf("clear quarantine: %d %v", code, out)
	}
	if code, _ := apiCall(t, h, "DELETE", "/detections", nil, true); code != 204 || len(p.det.List(0)) != 0 {
		t.Fatal("clear detections")
	}
	if code, out := apiCall(t, h, "GET", "/nothing", nil, true); code != 404 || out["code"] != "not_found" {
		t.Fatalf("unknown endpoint: %d %v", code, out)
	}
}
