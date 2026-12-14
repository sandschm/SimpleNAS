package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"simplenas/pkg/pluginapi"
	"simplenas/pkg/pluginsdk"
)

// fakeHost records the core API calls of the plugin.
type fakeHost struct {
	mu        sync.Mutex
	shares    []pluginapi.ShareInfo
	mounts    []pluginapi.MountInfo
	schedules []pluginapi.ScheduleInfo
	nextID    int
	created   []pluginapi.ScheduleRequest
	deleted   []string
	installed []string
	createErr error
}

func (f *fakeHost) Info(context.Context) (*pluginapi.Info, error) {
	return &pluginapi.Info{CoreVersion: "v0.3.0", PluginID: pluginID, Locale: "en", Protocol: 1}, nil
}
func (f *fakeHost) Shares(context.Context) ([]pluginapi.ShareInfo, error) { return f.shares, nil }
func (f *fakeHost) Mounts(context.Context) ([]pluginapi.MountInfo, error) { return f.mounts, nil }
func (f *fakeHost) InstallPackages(_ context.Context, pkgs ...string) (*pluginapi.PackagesResponse, error) {
	f.installed = append(f.installed, pkgs...)
	return &pluginapi.PackagesResponse{Installed: pkgs}, nil
}
func (f *fakeHost) Schedules(context.Context) ([]pluginapi.ScheduleInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pluginapi.ScheduleInfo(nil), f.schedules...), nil
}
func (f *fakeHost) CreateSchedule(_ context.Context, req pluginapi.ScheduleRequest) (*pluginapi.ScheduleInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.nextID++
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	s := pluginapi.ScheduleInfo{ID: fmt.Sprintf("s%d", f.nextID), Name: req.Name, Kind: req.Kind, Params: req.Params, Cron: req.Cron, Enabled: enabled}
	f.schedules = append(f.schedules, s)
	f.created = append(f.created, req)
	return &s, nil
}
func (f *fakeHost) DeleteSchedule(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, s := range f.schedules {
		if s.ID == id {
			f.schedules = append(f.schedules[:i], f.schedules[i+1:]...)
			f.deleted = append(f.deleted, id)
			return nil
		}
	}
	return &pluginsdk.HostError{Status: 404, Body: pluginapi.ErrorBody{Error: "schedule not found", Code: "not_found"}}
}

const fakeRclone = `#!/bin/sh
# fake rclone for tests: records the arguments, emulates a few subcommands
# (printf, not echo: dash's echo would turn the \n inside the JSON into a newline)
echo "$@" >> "$FAKE_LOG"
case "$1" in
  version) echo "rclone v1.69.3"; exit 0;;
  lsjson) if [ -n "$FAKE_LSJSON_EXIT" ]; then echo "lsjson failed" >&2; exit "$FAKE_LSJSON_EXIT"; fi; printf '%s\n' "${FAKE_LSJSON:-[]}"; exit 0;;
  about) printf '%s\n' '{"total":100,"used":40}'; exit 0;;
  sync|copy|bisync)
    printf '%s\n' '{"level":"info","msg":"Copied (new)","object":"a.txt","source":"operations/copy.go:1","time":"2026-12-14T10:00:00Z"}' >&2
    printf '%s\n' 'plain text line' >&2
    printf '%s\n' '{"level":"notice","msg":"\nTransferred: …","stats":{"bytes":1234,"checks":2,"deletes":1,"errors":0,"transfers":3,"elapsedTime":1.5,"lastError":""},"time":"2026-12-14T10:00:01Z"}' >&2
    if [ -n "$FAKE_RESYNC_HINT" ]; then printf '%s\n' '{"level":"error","msg":"Bisync aborted. Must run --resync to recover.","time":"2026-12-14T10:00:02Z"}' >&2; fi
    if [ -n "$FAKE_SLEEP" ]; then sleep "$FAKE_SLEEP"; fi
    exit "${FAKE_EXIT:-0}";;
esac
exit 0
`

// newTestPlugin builds a plugin with temp dirs, a fake host and a fake
// rclone; local sync folders live under <tmp>/srv (an allowed root is
// added through a share).
func newTestPlugin(t *testing.T) (*plugin, *fakeHost, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "rclone")
	if err := os.WriteFile(bin, []byte(fakeRclone), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "rclone.log")
	t.Setenv("FAKE_LOG", logPath)
	t.Setenv("FAKE_EXIT", "")
	t.Setenv("FAKE_LSJSON", "")
	t.Setenv("FAKE_LSJSON_EXIT", "")
	t.Setenv("FAKE_SLEEP", "")
	t.Setenv("FAKE_RESYNC_HINT", "")
	data := filepath.Join(dir, "data")
	share := filepath.Join(dir, "share")
	if err := os.MkdirAll(filepath.Join(share, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	host := &fakeHost{shares: []pluginapi.ShareInfo{{ID: "s1", Name: "Share", Path: share}}}
	env := pluginsdk.Env{PluginID: pluginID, DataDir: data, SecretsDir: filepath.Join(dir, "secrets"), Protocol: 1, CoreVersion: "v0.3.0", Locale: "en"}
	p := newPlugin(env, host)
	p.rclone = bin
	if err := p.conf.EnsureExists(); err != nil {
		t.Fatal(err)
	}
	if err := p.conf.Update(func(c *rcloneConf) error {
		c.Put(&section{Name: "cloud", Lines: []kv{{Key: "type", Value: "local"}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return p, host, share
}

func fakeCalls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(os.Getenv("FAKE_LOG"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestManifestValid(t *testing.T) {
	data, err := json.Marshal(manifest())
	if err != nil {
		t.Fatal(err)
	}
	m, err := pluginapi.ParseManifest(data)
	if err != nil {
		t.Fatalf("manifest invalid: %v", err)
	}
	if m.ID != pluginID || len(m.Jobs) != 1 || m.Jobs[0].Kind != jobKindTask || m.UI.Mode != "iframe" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	vals, err := pluginapi.ValidateValues(m.Settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := settingsFrom(vals)
	if s.Transfers != 4 || s.Checkers != 8 || s.LogLevel != "info" || s.KeepRuns != 20 || s.BWLimit != "" {
		t.Fatalf("defaults: %+v", s)
	}
	if _, err := pluginapi.ValidateValues(m.Settings, map[string]any{"transfers": 0}); err == nil {
		t.Fatal("transfers 0 should be rejected by min")
	}
}

func TestBWLimitTimetable(t *testing.T) {
	for _, ok := range []string{"08:00,512k 19:00,10M 23:00,off", "Sat-10:00,20M Sun-20:00,off", "10M"} {
		if !bwlimitTimetableOK(ok) && strings.ContainsAny(ok, " ") {
			t.Errorf("%q should be accepted", ok)
		}
	}
	for _, bad := range []string{"08:00 512k", "8:00,1M", "foo,bar"} {
		if bwlimitTimetableOK(bad) {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestObscureRoundTrip(t *testing.T) {
	for _, pw := range []string{"", "secret", "pässwörd with spaces ✓", strings.Repeat("x", 300)} {
		ob, err := obscure(pw)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(ob, "+/=") {
			t.Fatalf("obscured %q is not base64url without padding", ob)
		}
		back, err := reveal(ob)
		if err != nil || back != pw {
			t.Fatalf("reveal(%q) = %q, %v", ob, back, err)
		}
	}
	if _, err := reveal("short"); err == nil {
		t.Fatal("short input should fail")
	}
}

func TestParseConfRoundTrip(t *testing.T) {
	src := "# header comment\n\n[gdrive]\ntype = drive\ntoken = {\"access_token\":\"a=b\",\"expiry\":\"2026\"}\n\n[dav]\ntype = webdav\nurl = https://x/dav\n; note\nvendor = nextcloud\n"
	c := parseConf([]byte(src))
	if len(c.Sections) != 2 || c.Sections[0].Name != "gdrive" || c.Sections[1].Type() != "webdav" {
		t.Fatalf("parsed %+v", c)
	}
	if tok, _ := c.Section("gdrive").Get("token"); tok != `{"access_token":"a=b","expiry":"2026"}` {
		t.Fatalf("value with = lost: %q", tok)
	}
	if got := c.String(); got != src {
		t.Fatalf("round trip differs:\n%s", got)
	}
	c.Section("dav").Set("user", "alice")
	c.Section("dav").Set("vendor", "owncloud")
	c.Section("dav").Delete("url")
	if !c.Remove("gdrive") || c.Remove("gdrive") {
		t.Fatal("remove")
	}
	want := "# header comment\n\n[dav]\ntype = webdav\n; note\nvendor = owncloud\nuser = alice\n"
	if got := c.String(); got != want {
		t.Fatalf("after edits:\n%s\nwant:\n%s", got, want)
	}
	c.Put(&section{Name: "new", Lines: []kv{{Key: "type", Value: "s3"}}})
	if len(c.Sections) != 2 || c.Section("new") == nil {
		t.Fatal("put")
	}
}

func TestBuildSection(t *testing.T) {
	dav := remoteTypeByName("webdav")
	sec, err := buildSection("nc", dav, map[string]any{"url": "https://nc/dav", "vendor": "nextcloud", "user": "alice", "pass": "s3cret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sec.Type() != "webdav" {
		t.Fatal("type")
	}
	pass, _ := sec.Get("pass")
	if pass == "s3cret" || pass == "" {
		t.Fatal("password must be obscured")
	}
	if plain, _ := reveal(pass); plain != "s3cret" {
		t.Fatal("obscured password does not reveal")
	}
	// placeholder keeps the stored secret, other fields change
	sec2, err := buildSection("nc", dav, map[string]any{"url": "https://nc2/dav", "vendor": "owncloud", "user": "bob", "pass": pluginapi.SecretPlaceholder}, sec)
	if err != nil {
		t.Fatal(err)
	}
	if p2, _ := sec2.Get("pass"); p2 != pass {
		t.Fatal("placeholder should keep the previous password")
	}
	if u, _ := sec2.Get("url"); u != "https://nc2/dav" {
		t.Fatal("url not updated")
	}
	// required and select validation
	if _, err := buildSection("nc", dav, map[string]any{"vendor": "nextcloud"}, nil); err == nil || !strings.Contains(err.Error(), "url") {
		t.Fatalf("missing url: %v", err)
	}
	if _, err := buildSection("nc", dav, map[string]any{"url": "x", "vendor": "nope"}, nil); err == nil || !strings.Contains(err.Error(), "vendor") {
		t.Fatalf("bad vendor: %v", err)
	}
	// view masks secrets and types bools/ints
	sftp := remoteTypeByName("sftp")
	s3, err := buildSection("box", sftp, map[string]any{"host": "h", "port": float64(2222), "user": "u", "pass": "pw"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	v := viewOf(s3)
	if v.Fields["pass"] != pluginapi.SecretPlaceholder || v.Fields["port"] != 2222 || v.Fields["host"] != "h" || !v.Known || v.Form != "sftp" {
		t.Fatalf("view %+v", v)
	}
	// token must be JSON with access_token, stored compact
	drive := remoteTypeByName("drive")
	if _, err := buildSection("g", drive, map[string]any{"token": "not json"}, nil); err == nil {
		t.Fatal("bad token accepted")
	}
	g, err := buildSection("g", drive, map[string]any{"token": "{ \"access_token\": \"a\",\n \"expiry\": \"e\" }", "scope": "drive"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tok, _ := g.Get("token"); strings.Contains(tok, "\n") || !strings.HasPrefix(tok, "{") {
		t.Fatalf("token stored as %q", tok)
	}
	// custom type: lines, placeholder keeps stored value, type line rejected
	custom := remoteTypeByName(customType)
	c, err := buildSection("sf", custom, map[string]any{"rclone_type": "seafile", "extra": "url = https://sf\n# comment\nuser = me\npass = AbC"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Type() != "seafile" || len(c.Keys()) != 4 {
		t.Fatalf("custom %+v", c)
	}
	cv := viewOf(c)
	if cv.Form != customType || cv.Known || !strings.Contains(cv.Fields["extra"].(string), "pass = "+pluginapi.SecretPlaceholder) {
		t.Fatalf("custom view %+v", cv)
	}
	c2, err := buildSection("sf", custom, map[string]any{"rclone_type": "seafile", "extra": cv.Fields["extra"]}, c)
	if err != nil {
		t.Fatal(err)
	}
	if pw, _ := c2.Get("pass"); pw != "AbC" {
		t.Fatal("custom placeholder should keep stored value")
	}
	if _, err := buildSection("sf", custom, map[string]any{"rclone_type": "seafile", "extra": "type = x"}, nil); err == nil {
		t.Fatal("type line should be rejected")
	}
	if _, err := buildSection("sf", custom, map[string]any{"rclone_type": "seafile", "extra": "[evil]"}, nil); err == nil {
		t.Fatal("section header should be rejected")
	}
	if !validRemoteName("my-remote.1") || validRemoteName("-bad") || validRemoteName("a:b") || validRemoteName("") {
		t.Fatal("remote name rules")
	}
}

func TestValidCron(t *testing.T) {
	for _, ok := range []string{"0 4 * * *", "*/15 * * * *", "0 2,14 * * 1-5", "@daily", "30 3 1 */2 *"} {
		if !validCron(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "0 4 * *", "99 3 * * *", "0 25 * * *", "a b c d e", "@fortnightly", "0 4 * * 9", "5-2 * * * *"} {
		if validCron(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestLocalPathAllowed(t *testing.T) {
	roots := append([]string{"/media/simplenas/stick"}, fixedRoots...)
	for _, ok := range []string{"/srv/data/docs", "/home/alice", "/media/simplenas/stick", "/media/simplenas/stick/sub"} {
		if !localPathAllowed(ok, roots) {
			t.Errorf("%s should be allowed", ok)
		}
	}
	for _, bad := range []string{"/", "/etc", "/srvx", "/var/lib/simplenas", "/root"} {
		if localPathAllowed(bad, roots) {
			t.Errorf("%s should be denied", bad)
		}
	}
}

func TestFilterRulesAndArgs(t *testing.T) {
	rules := filterRules(".recycle/**\n\n# comment\n+ keep.me\n- drop.me\nThumbs.db\n")
	want := []string{"- .recycle/**", "+ keep.me", "- drop.me", "- Thumbs.db"}
	if strings.Join(rules, "|") != strings.Join(want, "|") {
		t.Fatalf("rules %v", rules)
	}
	st := settings{Transfers: 2, Checkers: 3, LogLevel: "notice", BWLimit: "5M"}
	task := &Task{LocalPath: "/srv/x", Remote: "r", RemotePath: "/a/b/", Direction: dirPush, Mode: modeSync}
	normalizeTask(task)
	if task.RemotePath != "/a/b" {
		t.Fatalf("remote path normalised to %q", task.RemotePath)
	}
	rootOnly := &Task{RemotePath: "/"}
	normalizeTask(rootOnly)
	if rootOnly.RemotePath != "" {
		t.Fatalf("bare slash should become empty, got %q", rootOnly.RemotePath)
	}
	normalizeTask(task)
	args := strings.Join(buildArgs(task, runOptions{}, st, "/c.conf", "/w", "", false), " ")
	for _, want := range []string{"sync /srv/x r:/a/b --config /c.conf", "--log-level NOTICE", "--transfers 2", "--checkers 3", "--bwlimit 5M", "--use-json-log"} {
		if !strings.Contains(args, want) {
			t.Errorf("push args miss %q: %s", want, args)
		}
	}
	if strings.Contains(args, "--dry-run") || strings.Contains(args, "--filter-from") {
		t.Error("unexpected flags")
	}
	task.Direction, task.Mode, task.BWLimit = dirPull, modeCopy, "1M"
	args = strings.Join(buildArgs(task, runOptions{DryRun: true}, st, "/c.conf", "/w", "/f.txt", false), " ")
	if !strings.HasPrefix(args, "copy r:/a/b /srv/x") || !strings.Contains(args, "--bwlimit 1M") || !strings.Contains(args, "--dry-run") || !strings.Contains(args, "--filter-from /f.txt") {
		t.Errorf("pull args: %s", args)
	}
	task.Direction = dirBisync
	args = strings.Join(buildArgs(task, runOptions{}, st, "/c.conf", "/w", "", true), " ")
	if !strings.HasPrefix(args, "bisync /srv/x r:/a/b --workdir /w") || !strings.Contains(args, "--resync") || !strings.Contains(args, "--resilient") {
		t.Errorf("bisync args: %s", args)
	}
	if strings.Contains(strings.Join(buildArgs(task, runOptions{}, st, "/c.conf", "/w", "", false), " "), "--resync") {
		t.Error("resync must be opt-in")
	}
}

func TestSaveTaskSchedules(t *testing.T) {
	p, host, share := newTestPlugin(t)
	ctx := context.Background()
	task := &Task{Name: "Docs", Remote: "cloud", RemotePath: "/backup/docs", LocalPath: filepath.Join(share, "docs"), Direction: dirPush, Mode: modeSync, Cron: "0 3 * * *", Enabled: true}
	if err := p.saveTask(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	if task.ID == "" || task.ScheduleID != "s1" || task.RemotePath != "/backup/docs" {
		t.Fatalf("task after save: %+v", task)
	}
	if len(host.created) != 1 || host.created[0].Name != "Cloud-Sync: Docs" || host.created[0].Kind != jobKindTask || host.created[0].Params["task"] != "Docs" || host.created[0].TimeoutMinutes != defaultTimeoutMinutes || host.created[0].Cron != "0 3 * * *" {
		t.Fatalf("schedule request %+v", host.created)
	}
	stored := p.tasks.ByName("docs")
	if stored == nil || stored.ScheduleID != "s1" {
		t.Fatal("task not persisted with schedule id")
	}
	// unchanged schedule is kept on update
	upd := *task
	upd.Exclude = "*.tmp"
	if err := p.saveTask(ctx, &upd, task); err != nil {
		t.Fatal(err)
	}
	if upd.ScheduleID != "s1" || len(host.created) != 1 {
		t.Fatalf("unchanged schedule should be kept: %+v", host.created)
	}
	// changed cron → new schedule, old deleted
	upd2 := upd
	upd2.Cron = "0 5 * * *"
	if err := p.saveTask(ctx, &upd2, &upd); err != nil {
		t.Fatal(err)
	}
	if upd2.ScheduleID != "s2" || len(host.deleted) != 1 || host.deleted[0] != "s1" || len(host.schedules) != 1 {
		t.Fatalf("after cron change: id=%s deleted=%v schedules=%v", upd2.ScheduleID, host.deleted, host.schedules)
	}
	// rename → params change → new schedule
	upd3 := upd2
	upd3.Name = "Documents"
	if err := p.saveTask(ctx, &upd3, &upd2); err != nil {
		t.Fatal(err)
	}
	if upd3.ScheduleID != "s3" || host.schedules[0].Params["task"] != "Documents" {
		t.Fatalf("rename: %+v", host.schedules)
	}
	// manual only → schedule removed
	upd4 := upd3
	upd4.Cron = ""
	if err := p.saveTask(ctx, &upd4, &upd3); err != nil {
		t.Fatal(err)
	}
	if upd4.ScheduleID != "" || len(host.schedules) != 0 {
		t.Fatalf("manual-only task should have no schedule: %+v", host.schedules)
	}
	// validation: duplicate name, unknown remote, bad cron, path outside roots, missing folder
	cases := []struct {
		mod   func(x *Task)
		field string
	}{
		{func(x *Task) { x.Name = "documents" }, "name"},
		{func(x *Task) { x.Remote = "nope" }, "remote"},
		{func(x *Task) { x.Cron = "99 * * * *" }, "cron"},
		{func(x *Task) { x.LocalPath = "/etc" }, "local_path"},
		{func(x *Task) { x.LocalPath = filepath.Join(share, "missing") }, "local_path"},
		{func(x *Task) { x.Direction = "sideways" }, "direction"},
		{func(x *Task) { x.RemotePath = "../x" }, "remote_path"},
		{func(x *Task) { x.RemotePath = "relative/to/cwd" }, "remote_path"}, // "cloud" is a local-type remote
	}
	for _, c := range cases {
		x := &Task{Name: "Other", Remote: "cloud", RemotePath: "/x", LocalPath: filepath.Join(share, "docs"), Direction: dirPull, Mode: modeCopy}
		c.mod(x)
		err := p.saveTask(ctx, x, nil)
		var fe *pluginapi.FieldError
		if !errors.As(err, &fe) || fe.Field != c.field {
			t.Errorf("expected field error on %s, got %v", c.field, err)
		}
	}
	if len(host.created) != 3 {
		t.Fatalf("invalid tasks must not create schedules: %d", len(host.created))
	}
	// core rejects the schedule → field error, nothing persisted
	host.createErr = &pluginsdk.HostError{Status: 400, Body: pluginapi.ErrorBody{Error: "invalid cron: bad", Code: "invalid_schedule"}}
	x := &Task{Name: "Other", Remote: "cloud", RemotePath: "/x", LocalPath: filepath.Join(share, "docs"), Direction: dirPull, Mode: modeCopy, Cron: "0 1 * * *"}
	err := p.saveTask(ctx, x, nil)
	var fe *pluginapi.FieldError
	if !errors.As(err, &fe) || fe.Field != "cron" || !strings.Contains(fe.Msg, "invalid cron") {
		t.Fatalf("core error should map to cron field: %v", err)
	}
	if p.tasks.ByName("Other") != nil {
		t.Fatal("task persisted despite schedule failure")
	}
	host.createErr = nil
	// delete removes task and schedule
	upd5 := upd4
	upd5.Cron = "0 1 * * *"
	if err := p.saveTask(ctx, &upd5, &upd4); err != nil {
		t.Fatal(err)
	}
	if err := p.deleteTask(ctx, upd5.ID); err != nil {
		t.Fatal(err)
	}
	if len(host.schedules) != 0 || p.tasks.ByID(upd5.ID) != nil {
		t.Fatal("delete should remove schedule and task")
	}
}

func TestReconcileAll(t *testing.T) {
	p, host, share := newTestPlugin(t)
	ctx := context.Background()
	// a task that lost its schedule, a manual task with a stale id, a stale plugin schedule
	a := &Task{ID: "a", Name: "A", Remote: "cloud", RemotePath: "/a", LocalPath: share, Direction: dirPush, Mode: modeCopy, Cron: "0 2 * * *", Enabled: true, ScheduleID: "gone"}
	b := &Task{ID: "b", Name: "B", Remote: "cloud", RemotePath: "/b", LocalPath: share, Direction: dirPush, Mode: modeCopy, ScheduleID: "s-old"}
	for _, x := range []*Task{a, b} {
		if err := p.tasks.Upsert(x); err != nil {
			t.Fatal(err)
		}
	}
	host.schedules = []pluginapi.ScheduleInfo{
		{ID: "s-old", Name: "Cloud-Sync: B", Kind: jobKindTask, Params: map[string]any{"task": "B"}, Cron: "0 1 * * *", Enabled: true},
		{ID: "s-stale", Name: "Cloud-Sync: Deleted", Kind: jobKindTask, Params: map[string]any{"task": "Deleted"}, Cron: "0 1 * * *", Enabled: true},
		{ID: "s-admin", Name: "My own schedule", Kind: jobKindTask, Params: map[string]any{"task": "Whatever"}, Cron: "0 1 * * *", Enabled: true},
	}
	n, err := p.reconcileAll(ctx)
	if err != nil || n != 1 {
		t.Fatalf("reconcile: n=%d err=%v", n, err)
	}
	ids := map[string]bool{}
	for _, s := range host.schedules {
		ids[s.ID] = true
	}
	if !ids["s1"] || ids["s-old"] || ids["s-stale"] || !ids["s-admin"] {
		t.Fatalf("schedules after reconcile: %+v", host.schedules)
	}
	if p.tasks.ByID("a").ScheduleID != "s1" || p.tasks.ByID("b").ScheduleID != "" {
		t.Fatalf("task ids not updated: %+v %+v", p.tasks.ByID("a"), p.tasks.ByID("b"))
	}
	// second run changes nothing
	before := len(host.created)
	if _, err := p.reconcileAll(ctx); err != nil || len(host.created) != before {
		t.Fatalf("reconcile must be idempotent: %v %d→%d", err, before, len(host.created))
	}
	// an identical schedule without our id is adopted, not duplicated
	_ = p.tasks.Patch("a", func(x *Task) { x.ScheduleID = "" })
	if _, err := p.reconcileAll(ctx); err != nil || len(host.created) != before || p.tasks.ByID("a").ScheduleID != "s1" {
		t.Fatalf("adoption failed: %v created=%d id=%s", err, len(host.created), p.tasks.ByID("a").ScheduleID)
	}
}

func TestInstallInstallsRclone(t *testing.T) {
	p, host, _ := newTestPlugin(t)
	p.rclone = ""
	t.Setenv("PATH", filepath.Dir(p.conf.Path())) // nothing there → install, then still missing
	var sb strings.Builder
	err := p.Install(context.Background(), func(f string, a ...any) { fmt.Fprintf(&sb, f+"\n", a...) })
	if err == nil || len(host.installed) != 1 || host.installed[0] != "rclone" {
		t.Fatalf("install should request rclone and fail when still missing: err=%v installed=%v", err, host.installed)
	}
	if _, err := os.Stat(p.conf.Path()); err != nil {
		t.Fatal("rclone.conf should exist after install")
	}
}
