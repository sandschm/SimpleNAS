package main

import (
	"context"
	"encoding/json"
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

func mkTask(share string, dir, mode string) *Task {
	return &Task{Name: "T", Remote: "cloud", RemotePath: "/backup", LocalPath: filepath.Join(share, "docs"), Direction: dir, Mode: mode, Exclude: ".recycle/**"}
}

func TestRunSuccessAndHistory(t *testing.T) {
	p, _, share := newTestPlugin(t)
	ctx := context.Background()
	task := mkTask(share, dirPush, modeCopy)
	if err := p.saveTask(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	run, err := p.runner.RunSync(ctx, task, runOptions{Trigger: "schedule"})
	if err != nil {
		t.Fatal(err)
	}
	if run.OK == nil || !*run.OK {
		t.Fatalf("run failed: %+v", run)
	}
	if run.Message != "3 files transferred (1.2 KiB), 1 deleted, 2 checked" {
		t.Fatalf("message %q", run.Message)
	}
	if run.Stats == nil || run.Stats.Transfers != 3 || run.Stats.Bytes != 1234 {
		t.Fatalf("stats %+v", run.Stats)
	}
	lines := strings.Join(run.LogLines(), "\n")
	for _, want := range []string{"$ rclone copy " + filepath.Join(share, "docs") + " cloud:/backup", "INFO   a.txt: Copied (new)", "plain text line", "STATS  3 files, 1.2 KiB, 2 checked, 1 deleted, 0 errors, 2s", "--filter-from"} {
		if !strings.Contains(lines, want) {
			t.Errorf("log misses %q:\n%s", want, lines)
		}
	}
	calls := fakeCalls(t)
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "copy ") {
		t.Fatalf("rclone calls: %v", calls)
	}
	if _, err := os.Stat(filepath.Join(p.env.DataDir, "tmp")); err != nil {
		t.Fatal("tmp dir")
	}
	if entries, _ := os.ReadDir(filepath.Join(p.env.DataDir, "tmp")); len(entries) != 0 {
		t.Fatal("filter file should be removed after the run")
	}
	hist := p.runner.History(task.ID)
	if len(hist) != 1 || hist[0].ID != run.ID || hist[0].Log != nil {
		t.Fatalf("history %+v", hist)
	}
	full := p.runner.GetRun(task.ID, run.ID)
	if full == nil || len(full.Log) == 0 {
		t.Fatal("GetRun should return the log")
	}
	if last := p.runner.LastRun(task.ID); last == nil || last.ID != run.ID {
		t.Fatal("LastRun")
	}
	// history is trimmed to keep_runs
	p.mu.Lock()
	p.settings.KeepRuns = 5
	p.mu.Unlock()
	for i := 0; i < 6; i++ {
		if _, err := p.runner.RunSync(ctx, task, runOptions{Trigger: "manual"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(p.runner.History(task.ID)); got != 5 {
		t.Fatalf("history should be trimmed to 5, got %d", got)
	}
	p.runner.DeleteHistory(task.ID)
	if len(p.runner.History(task.ID)) != 0 {
		t.Fatal("DeleteHistory")
	}
}

func TestRunJobThroughProtocol(t *testing.T) {
	p, _, share := newTestPlugin(t)
	task := mkTask(share, dirPull, modeCopy)
	if err := p.saveTask(context.Background(), task, nil); err != nil {
		t.Fatal(err)
	}
	h := pluginsdk.Handler(p, p.env)
	body, _ := json.Marshal(pluginapi.JobRunRequest{Kind: jobKindTask, Params: map[string]any{"task": "t"}, RunID: "r1"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/jobs/run", strings.NewReader(string(body))))
	var resp pluginapi.JobRunResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != 200 || !resp.OK || !strings.Contains(resp.Log, "$ rclone copy cloud:/backup") || !strings.HasPrefix(resp.Message, "3 files") {
		t.Fatalf("job run: %d %+v", rec.Code, resp)
	}
	body, _ = json.Marshal(pluginapi.JobRunRequest{Kind: jobKindTask, Params: map[string]any{"task": "nope"}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/jobs/run", strings.NewReader(string(body))))
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.OK || !strings.Contains(resp.Message, "does not exist") {
		t.Fatalf("unknown task: %+v", resp)
	}
	if h := p.Health(context.Background()); h.Status != pluginapi.HealthOK || h.Details["running"] == nil {
		t.Fatalf("health %+v", h)
	}
}

func TestRunSafetyStops(t *testing.T) {
	p, _, share := newTestPlugin(t)
	ctx := context.Background()
	empty := filepath.Join(share, "empty")
	_ = os.MkdirAll(empty, 0o755)
	_ = os.WriteFile(filepath.Join(share, "docs", "file.txt"), []byte("x"), 0o644)

	push := mkTask(share, dirPush, modeSync)
	push.LocalPath = empty
	if err := p.saveTask(ctx, push, nil); err != nil {
		t.Fatal(err)
	}
	run, _ := p.runner.RunSync(ctx, push, runOptions{})
	if *run.OK || !strings.Contains(run.Message, "Safety stop") || len(fakeCalls(t)) != 0 {
		t.Fatalf("empty local push should stop before rclone: %+v calls=%v", run, fakeCalls(t))
	}
	run, _ = p.runner.RunSync(ctx, push, runOptions{Force: true})
	if !*run.OK || len(fakeCalls(t)) != 1 {
		t.Fatalf("force should run: %+v", run)
	}
	run, _ = p.runner.RunSync(ctx, push, runOptions{DryRun: true})
	if !*run.OK || !strings.HasPrefix(run.Message, "Dry run: ") {
		t.Fatalf("dry run skips the check: %+v", run)
	}

	pull := mkTask(share, dirPull, modeSync)
	pull.Name = "Pull"
	if err := p.saveTask(ctx, pull, nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LSJSON", "[]")
	run, _ = p.runner.RunSync(ctx, pull, runOptions{})
	if *run.OK || !strings.Contains(run.Message, "Safety stop") {
		t.Fatalf("empty remote pull into non-empty local should stop: %+v", run)
	}
	t.Setenv("FAKE_LSJSON_EXIT", "3")
	run, _ = p.runner.RunSync(ctx, pull, runOptions{})
	if *run.OK || !strings.Contains(run.Message, "Safety stop") {
		t.Fatalf("missing remote dir counts as empty: %+v", run)
	}
	t.Setenv("FAKE_LSJSON_EXIT", "7")
	run, _ = p.runner.RunSync(ctx, pull, runOptions{})
	if *run.OK || !strings.Contains(run.Message, "not reachable") {
		t.Fatalf("listing failure should fail the run: %+v", run)
	}
	t.Setenv("FAKE_LSJSON_EXIT", "")
	t.Setenv("FAKE_LSJSON", `[{"Name":"a","IsDir":true}]`)
	run, _ = p.runner.RunSync(ctx, pull, runOptions{})
	if !*run.OK {
		t.Fatalf("non-empty remote should sync: %+v", run)
	}
	// unmounted drive under the local path
	p.host.(*fakeHost).mounts = []pluginapi.MountInfo{{ID: "m1", MountPoint: share, Mounted: false}}
	run, _ = p.runner.RunSync(ctx, pull, runOptions{})
	if *run.OK || !strings.Contains(run.Message, "not mounted") {
		t.Fatalf("unmounted drive should stop: %+v", run)
	}
}

func TestRunFailureAndBisync(t *testing.T) {
	p, _, share := newTestPlugin(t)
	ctx := context.Background()
	task := mkTask(share, dirPush, modeCopy)
	if err := p.saveTask(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_EXIT", "6")
	run, _ := p.runner.RunSync(ctx, task, runOptions{})
	if *run.OK || run.ExitCode != 6 || !strings.Contains(run.Message, "some files could not be transferred") || !strings.Contains(run.Message, "exit code 6") {
		t.Fatalf("failure message: %+v", run)
	}
	if h := p.Health(ctx); h.Status != pluginapi.HealthDegraded {
		t.Fatalf("health should be degraded after a failed run: %+v", h)
	}
	t.Setenv("FAKE_EXIT", "")

	bi := mkTask(share, dirBisync, "")
	bi.Name = "Two-way"
	if err := p.saveTask(ctx, bi, nil); err != nil {
		t.Fatal(err)
	}
	run, _ = p.runner.RunSync(ctx, bi, runOptions{})
	if !*run.OK || !run.Resync || !strings.Contains(run.Command, "--resync") || !strings.HasPrefix(run.Message, "Bisync: ") || !strings.HasSuffix(run.Message, "(Resync)") {
		t.Fatalf("first bisync run should resync: %+v", run)
	}
	if !p.tasks.ByID(bi.ID).BisyncReady {
		t.Fatal("BisyncReady should be set")
	}
	bi = p.tasks.ByID(bi.ID)
	run, _ = p.runner.RunSync(ctx, bi, runOptions{})
	if run.Resync || strings.Contains(run.Command, "--resync") {
		t.Fatalf("second run must not resync: %+v", run)
	}
	t.Setenv("FAKE_EXIT", "7")
	t.Setenv("FAKE_RESYNC_HINT", "1")
	run, _ = p.runner.RunSync(ctx, bi, runOptions{})
	if *run.OK || !strings.Contains(run.Message, "resyncs automatically") || p.tasks.ByID(bi.ID).BisyncReady {
		t.Fatalf("resync hint should reset the flag: %+v ready=%v", run, p.tasks.ByID(bi.ID).BisyncReady)
	}
}

func TestRunCancelAndConcurrency(t *testing.T) {
	p, _, share := newTestPlugin(t)
	ctx := context.Background()
	task := mkTask(share, dirPush, modeCopy)
	if err := p.saveTask(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SLEEP", "5")
	run, err := p.runner.Start(task, runOptions{Trigger: "manual"})
	if err != nil || run.OK != nil {
		t.Fatalf("start: %v %+v", err, run)
	}
	if _, err := p.runner.Start(task, runOptions{}); err != errRunning {
		t.Fatalf("second start should be refused: %v", err)
	}
	edited := *task // the API hands saveTask its own copy; the runner keeps reading task
	if err := p.saveTask(ctx, &edited, task); err == nil {
		t.Fatal("editing a running task should be refused")
	}
	if !p.runner.IsRunning(task.ID) || len(p.runner.RunningNames()) != 1 {
		t.Fatal("should be running")
	}
	time.Sleep(200 * time.Millisecond)
	if !p.runner.Cancel(task.ID) {
		t.Fatal("cancel")
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.runner.IsRunning(task.ID) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	last := p.runner.LastRun(task.ID)
	if last == nil || last.OK == nil || *last.OK || last.Message != "cancelled" {
		t.Fatalf("cancelled run: %+v", last)
	}
	if p.runner.Cancel(task.ID) {
		t.Fatal("cancel of idle task should be false")
	}
}

func TestLogBuf(t *testing.T) {
	b := newLogBuf()
	for i := 0; i < logHead+logTail+50; i++ {
		b.Add(strings.Repeat("x", 1) + string(rune('0'+i%10)))
	}
	lines, omitted := b.Lines()
	if len(lines) != logHead+logTail || omitted != 50 {
		t.Fatalf("len=%d omitted=%d", len(lines), omitted)
	}
	r := &Run{Log: lines, Omitted: omitted}
	out := r.LogLines()
	if len(out) != len(lines)+1 || !strings.Contains(out[logHead], "50 lines omitted") {
		t.Fatalf("marker missing: %q", out[logHead])
	}
}

// ----- the plugin's own API

func apiCall(t *testing.T, h http.Handler, method, path string, body any, admin bool) (int, map[string]any) {
	t.Helper()
	var rd = strings.NewReader("")
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, "/v1/api"+path, rd)
	req.Header.Set(pluginapi.HeaderUser, "alice")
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

func TestAPI(t *testing.T) {
	p, _, share := newTestPlugin(t)
	h := pluginsdk.Handler(p, p.env)

	if code, out := apiCall(t, h, "GET", "/status", nil, false); code != 403 || out["code"] != "admin_required" {
		t.Fatalf("non-admin: %d %v", code, out)
	}
	code, out := apiCall(t, h, "GET", "/status", nil, true)
	if code != 200 || out["remotes"] != float64(1) || out["rclone"].(map[string]any)["available"] != true {
		t.Fatalf("status: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "GET", "/remote-types", nil, true); code != 200 || len(out["types"].([]any)) < 10 {
		t.Fatalf("remote-types: %d", code)
	}
	// create a webdav remote; secrets masked in list
	code, out = apiCall(t, h, "POST", "/remotes", remoteInput{Name: "nc", Type: "webdav", Fields: map[string]any{"url": "https://nc/dav", "vendor": "nextcloud", "user": "a", "pass": "pw"}}, true)
	if code != 201 || out["remote"].(map[string]any)["fields"].(map[string]any)["pass"] != pluginapi.SecretPlaceholder {
		t.Fatalf("create remote: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "POST", "/remotes", remoteInput{Name: "nc", Type: "webdav", Fields: map[string]any{"url": "x", "vendor": "nextcloud"}}, true); code != 400 || out["field"] != "name" {
		t.Fatalf("duplicate remote: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "POST", "/remotes", remoteInput{Name: "bad name", Type: "webdav"}, true); code != 400 || out["field"] != "name" {
		t.Fatalf("bad name: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "POST", "/remotes", remoteInput{Name: "x", Type: "nope"}, true); code != 400 || out["field"] != "type" {
		t.Fatalf("bad type: %d %v", code, out)
	}
	code, out = apiCall(t, h, "GET", "/remotes", nil, true)
	if code != 200 || len(out["remotes"].([]any)) != 2 {
		t.Fatalf("list remotes: %d %v", code, out)
	}
	// update keeps the password behind the placeholder, type cannot change
	code, out = apiCall(t, h, "PUT", "/remotes/nc", remoteInput{Fields: map[string]any{"url": "https://nc2/dav", "vendor": "owncloud", "user": "b", "pass": pluginapi.SecretPlaceholder}}, true)
	if code != 200 || out["remote"].(map[string]any)["fields"].(map[string]any)["url"] != "https://nc2/dav" {
		t.Fatalf("update remote: %d %v", code, out)
	}
	sec, _ := p.conf.Get("nc")
	if pw, _ := sec.Get("pass"); pw == "" {
		t.Fatal("password lost on update")
	} else if plain, _ := reveal(pw); plain != "pw" {
		t.Fatal("password changed on update")
	}
	if code, out := apiCall(t, h, "PUT", "/remotes/nc", remoteInput{Type: "sftp", Fields: map[string]any{}}, true); code != 400 || out["field"] != "type" {
		t.Fatalf("type change: %d %v", code, out)
	}
	if code, _ := apiCall(t, h, "PUT", "/remotes/missing", remoteInput{Fields: map[string]any{}}, true); code != 404 {
		t.Fatalf("update missing: %d", code)
	}
	// test endpoint uses the fake rclone
	t.Setenv("FAKE_LSJSON", `[{"Name":"docs","IsDir":true},{"Name":"a.txt","IsDir":false}]`)
	code, out = apiCall(t, h, "POST", "/remotes/nc/test", nil, true)
	if code != 200 || out["ok"] != true || out["entries"] != float64(2) || out["about"] == nil {
		t.Fatalf("test remote: %d %v", code, out)
	}
	t.Setenv("FAKE_LSJSON_EXIT", "1")
	if code, out := apiCall(t, h, "POST", "/remotes/nc/test", nil, true); code != 200 || out["ok"] != false || out["message"] != "lsjson failed" {
		t.Fatalf("failed test: %d %v", code, out)
	}
	t.Setenv("FAKE_LSJSON_EXIT", "")
	// obscure helper
	code, out = apiCall(t, h, "POST", "/obscure", map[string]any{"value": "pw"}, true)
	if code != 200 {
		t.Fatalf("obscure: %d", code)
	}
	if plain, _ := reveal(out["obscured"].(string)); plain != "pw" {
		t.Fatal("obscure endpoint")
	}
	// locations
	code, out = apiCall(t, h, "GET", "/locations", nil, true)
	if code != 200 || len(out["shares"].([]any)) != 1 || len(out["roots"].([]any)) != len(fixedRoots) {
		t.Fatalf("locations: %d %v", code, out)
	}
	// tasks
	code, out = apiCall(t, h, "POST", "/tasks", taskInput{Name: "Docs", Remote: "nc", RemotePath: "docs", LocalPath: filepath.Join(share, "docs"), Direction: dirPush, Mode: modeCopy, Cron: "0 3 * * *"}, true)
	if code != 201 {
		t.Fatalf("create task: %d %v", code, out)
	}
	task := out["task"].(map[string]any)
	id := task["id"].(string)
	if task["schedule_id"] != "s1" || task["running"] != false || task["last_run"] != nil {
		t.Fatalf("task view: %v", task)
	}
	if code, out := apiCall(t, h, "POST", "/tasks", taskInput{Name: "Docs", Remote: "nc", LocalPath: share, Direction: dirPush}, true); code != 400 || out["field"] != "name" {
		t.Fatalf("duplicate task: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "DELETE", "/remotes/nc", nil, true); code != 409 || out["code"] != "in_use" {
		t.Fatalf("remote in use: %d %v", code, out)
	}
	code, out = apiCall(t, h, "POST", "/tasks/"+id+"/run", runOptions{DryRun: true}, true)
	if code != 202 || out["run"].(map[string]any)["dry_run"] != true {
		t.Fatalf("run: %d %v", code, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.runner.IsRunning(id) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	code, out = apiCall(t, h, "GET", "/tasks/"+id+"/runs", nil, true)
	runs := out["runs"].([]any)
	if code != 200 || len(runs) != 1 || runs[0].(map[string]any)["ok"] != true || runs[0].(map[string]any)["log"] != nil {
		t.Fatalf("runs: %d %v", code, out)
	}
	rid := runs[0].(map[string]any)["id"].(string)
	code, out = apiCall(t, h, "GET", "/tasks/"+id+"/runs/"+rid, nil, true)
	if code != 200 || len(out["run"].(map[string]any)["log"].([]any)) == 0 {
		t.Fatalf("run detail: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "POST", "/tasks/"+id+"/cancel", nil, true); code != 409 || out["code"] != "not_running" {
		t.Fatalf("cancel idle: %d %v", code, out)
	}
	code, out = apiCall(t, h, "GET", "/tasks", nil, true)
	if code != 200 || out["tasks"].([]any)[0].(map[string]any)["last_run"] == nil {
		t.Fatalf("tasks list: %d %v", code, out)
	}
	code, out = apiCall(t, h, "PUT", "/tasks/"+id, taskInput{Name: "Docs", Remote: "nc", RemotePath: "docs", LocalPath: filepath.Join(share, "docs"), Direction: dirPush, Mode: modeCopy}, true)
	if code != 200 || out["task"].(map[string]any)["schedule_id"] != nil {
		t.Fatalf("update task: %d %v", code, out)
	}
	if code, _ := apiCall(t, h, "DELETE", "/tasks/"+id, nil, true); code != 204 {
		t.Fatalf("delete task: %d", code)
	}
	if code, _ := apiCall(t, h, "DELETE", "/tasks/"+id, nil, true); code != 404 {
		t.Fatalf("delete twice: %d", code)
	}
	if code, _ := apiCall(t, h, "DELETE", "/remotes/nc", nil, true); code != 204 {
		t.Fatalf("delete remote: %d", code)
	}
	if code, out := apiCall(t, h, "GET", "/nothing", nil, true); code != 404 || out["code"] != "not_found" {
		t.Fatalf("unknown: %d %v", code, out)
	}
}

func TestOneDriveDrives(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":{"message":"InvalidAuthenticationToken"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"value":[{"id":"d1","driveType":"personal","name":"OneDrive","owner":{"user":{"displayName":"Alice"}}}]}`))
	}))
	defer srv.Close()
	old := graphDrivesURL
	graphDrivesURL = srv.URL
	defer func() { graphDrivesURL = old }()
	drives, err := listOneDrives(context.Background(), "tok")
	if err != nil || len(drives) != 1 || drives[0].ID != "d1" || drives[0].Type != "personal" || drives[0].Owner != "Alice" {
		t.Fatalf("%v %+v", err, drives)
	}
	if _, err := listOneDrives(context.Background(), "bad"); err == nil || !strings.Contains(err.Error(), "InvalidAuthenticationToken") {
		t.Fatalf("error passthrough: %v", err)
	}
	p, _, _ := newTestPlugin(t)
	h := pluginsdk.Handler(p, p.env)
	if code, out := apiCall(t, h, "POST", "/onedrive/drives", map[string]any{"token": `{"access_token":"tok"}`}, true); code != 200 || len(out["drives"].([]any)) != 1 {
		t.Fatalf("api: %d %v", code, out)
	}
	if code, out := apiCall(t, h, "POST", "/onedrive/drives", map[string]any{"token": `nope`}, true); code != 400 || out["field"] != "token" {
		t.Fatalf("bad token: %d %v", code, out)
	}
}
