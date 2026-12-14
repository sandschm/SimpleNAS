package scheduler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type apiErr struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

func newTestServer(t *testing.T, s *Scheduler) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	adm := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Adm", "1")
			h(w, r)
		}
	}
	s.RegisterRoutes(mux, adm)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func do(t *testing.T, srv *httptest.Server, method, path, body string) (int, []byte, http.Header) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b, res.Header
}

func decodeInto(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
}

func TestHTTPFlow(t *testing.T) {
	s, clk, _ := newTestScheduler(t)
	s.Register(testKind("core.test"), okHandler)
	srv := newTestServer(t, s)

	// kinds
	code, body, hdr := do(t, srv, "GET", "/api/v1/jobs", "")
	if code != 200 || hdr.Get("X-Adm") != "1" {
		t.Fatalf("GET jobs: %d %s (adm=%q)", code, body, hdr.Get("X-Adm"))
	}
	var kinds struct {
		Kinds []Kind `json:"kinds"`
	}
	decodeInto(t, body, &kinds)
	if len(kinds.Kinds) != 1 || kinds.Kinds[0].Kind != "core.test" || len(kinds.Kinds[0].Params) != 8 {
		t.Fatalf("kinds: %s", body)
	}

	// empty list is [] not null
	code, body, _ = do(t, srv, "GET", "/api/v1/schedules", "")
	if code != 200 || !bytes.Contains(body, []byte(`"schedules":[]`)) {
		t.Fatalf("GET schedules empty: %d %s", code, body)
	}

	// create
	code, body, _ = do(t, srv, "POST", "/api/v1/schedules",
		`{"name":"Nightly","kind":"core.test","cron":"0 3 * * *","params":{"name":"x","share_id":"s1"},"timeout_minutes":30}`)
	if code != 201 {
		t.Fatalf("POST: %d %s", code, body)
	}
	var sc Schedule
	decodeInto(t, body, &sc)
	if sc.ID == "" || sc.Name != "Nightly" || !sc.Enabled || sc.TimeoutMinutes != 30 || sc.NextRun == nil {
		t.Fatalf("created: %s", body)
	}
	var raw map[string]json.RawMessage
	decodeInto(t, body, &raw)
	for _, k := range []string{"id", "name", "kind", "params", "cron", "enabled", "timeout_minutes", "created", "updated", "next_run", "orphaned", "running"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("schedule JSON lacks %q: %s", k, body)
		}
	}
	if _, ok := raw["last_run"]; ok {
		t.Fatalf("last_run should be omitted before the first run")
	}

	// list / get
	code, body, _ = do(t, srv, "GET", "/api/v1/schedules", "")
	var list struct {
		Schedules []Schedule `json:"schedules"`
	}
	decodeInto(t, body, &list)
	if code != 200 || len(list.Schedules) != 1 || list.Schedules[0].ID != sc.ID {
		t.Fatalf("GET list: %d %s", code, body)
	}
	code, body, _ = do(t, srv, "GET", "/api/v1/schedules/"+sc.ID, "")
	if code != 200 || !bytes.Contains(body, []byte(`"id":"`+sc.ID+`"`)) {
		t.Fatalf("GET one: %d %s", code, body)
	}

	// run
	code, body, _ = do(t, srv, "POST", "/api/v1/schedules/"+sc.ID+"/run", "")
	if code != 202 {
		t.Fatalf("POST run: %d %s", code, body)
	}
	var runResp struct {
		RunID string `json:"run_id"`
	}
	decodeInto(t, body, &runResp)
	if runResp.RunID == "" {
		t.Fatalf("run_id missing: %s", body)
	}
	var runs struct {
		Runs []Run `json:"runs"`
	}
	waitFor(t, "run via HTTP", func() bool {
		code, body, _ = do(t, srv, "GET", "/api/v1/schedules/"+sc.ID+"/runs", "")
		runs.Runs = nil
		decodeInto(t, body, &runs)
		return code == 200 && len(runs.Runs) == 1 && runs.Runs[0].OK != nil
	})
	r := runs.Runs[0]
	if r.ID != runResp.RunID || !*r.OK || r.Trigger != "manual" || r.Message != "done" || r.ScheduleID != sc.ID || r.Kind != "core.test" {
		t.Fatalf("run record: %s", body)
	}
	var rawRuns struct {
		Runs []map[string]json.RawMessage `json:"runs"`
	}
	decodeInto(t, body, &rawRuns)
	for _, k := range []string{"id", "started", "finished", "ok", "message", "schedule_id", "kind", "trigger", "log"} {
		if _, ok := rawRuns.Runs[0][k]; !ok {
			t.Fatalf("run JSON lacks %q: %s", k, body)
		}
	}
	code, body, _ = do(t, srv, "GET", "/api/v1/schedules/"+sc.ID, "")
	var after Schedule
	decodeInto(t, body, &after)
	if after.LastRun == nil || after.LastRun.ID != runResp.RunID || after.Running {
		t.Fatalf("schedule after run: %s", body)
	}

	// update
	clk.Advance(time.Minute)
	code, body, _ = do(t, srv, "PUT", "/api/v1/schedules/"+sc.ID,
		`{"name":"Renamed","kind":"core.test","cron":"@weekly","enabled":false,"params":{"name":"x","share_id":"s1"}}`)
	var upd Schedule
	decodeInto(t, body, &upd)
	if code != 200 || upd.Name != "Renamed" || upd.Enabled || upd.NextRun != nil || upd.Cron != "@weekly" || upd.LastRun == nil {
		t.Fatalf("PUT: %d %s", code, body)
	}

	// delete
	code, body, _ = do(t, srv, "DELETE", "/api/v1/schedules/"+sc.ID, "")
	if code != 204 || len(body) != 0 {
		t.Fatalf("DELETE: %d %s", code, body)
	}
	code, body, _ = do(t, srv, "GET", "/api/v1/schedules/"+sc.ID, "")
	var e apiErr
	decodeInto(t, body, &e)
	if code != 404 || e.Code != "not_found" {
		t.Fatalf("GET deleted: %d %s", code, body)
	}
}

func TestHTTPErrors(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	s.Register(testKind("core.test"), okHandler)
	release := make(chan struct{})
	defer close(release)
	s.Register(simpleKind("core.slow"), blockingHandler(release))
	srv := newTestServer(t, s)
	slow := mustCreate(t, s, Spec{Name: "slow", Kind: "core.slow", Cron: "@daily"})
	if _, err := s.RunNow(slow.ID); err != nil {
		t.Fatal(err)
	}

	valid := `"name":"x","params":{"name":"x","share_id":"s1"}`
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		status int
		code   string
	}{
		{"unknown kind", "POST", "/api/v1/schedules", `{` + valid + `,"kind":"core.nope","cron":"@daily"}`, 400, "unknown_kind"},
		{"invalid cron", "POST", "/api/v1/schedules", `{` + valid + `,"kind":"core.test","cron":"@every 1h"}`, 400, "invalid_cron"},
		{"six fields", "POST", "/api/v1/schedules", `{` + valid + `,"kind":"core.test","cron":"* * * * * *"}`, 400, "invalid_cron"},
		{"invalid params", "POST", "/api/v1/schedules", `{"name":"x","kind":"core.test","cron":"@daily","params":{"name":"x"}}`, 400, "invalid_params"},
		{"params wrong type", "POST", "/api/v1/schedules", `{"name":"x","kind":"core.test","cron":"@daily","params":{"name":"x","share_id":"s","count":"3"}}`, 400, "invalid_params"},
		{"missing name", "POST", "/api/v1/schedules", `{"kind":"core.test","cron":"@daily","params":{"name":"x","share_id":"s1"}}`, 400, "bad_request"},
		{"bad timeout", "POST", "/api/v1/schedules", `{` + valid + `,"kind":"core.test","cron":"@daily","timeout_minutes":9999}`, 400, "bad_request"},
		{"invalid json", "POST", "/api/v1/schedules", `{nope`, 400, "bad_request"},
		{"empty body", "POST", "/api/v1/schedules", ``, 400, "bad_request"},
		{"unknown field", "POST", "/api/v1/schedules", `{` + valid + `,"kind":"core.test","cron":"@daily","bogus":1}`, 400, "bad_request"},
		{"get missing", "GET", "/api/v1/schedules/deadbeef", ``, 404, "not_found"},
		{"put missing", "PUT", "/api/v1/schedules/deadbeef", `{` + valid + `,"kind":"core.test","cron":"@daily"}`, 404, "not_found"},
		{"delete missing", "DELETE", "/api/v1/schedules/deadbeef", ``, 404, "not_found"},
		{"run missing", "POST", "/api/v1/schedules/deadbeef/run", ``, 404, "not_found"},
		{"runs missing", "GET", "/api/v1/schedules/deadbeef/runs", ``, 404, "not_found"},
		{"run while running", "POST", "/api/v1/schedules/" + slow.ID + "/run", ``, 409, "running"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := do(t, srv, tc.method, tc.path, tc.body)
			var e apiErr
			decodeInto(t, body, &e)
			if code != tc.status || e.Code != tc.code {
				t.Fatalf("got %d %s, want %d %s", code, body, tc.status, tc.code)
			}
			if e.Error == "" {
				t.Fatalf("error message missing: %s", body)
			}
		})
	}
	// nothing was created by the failing requests
	list, _ := s.List()
	if len(list) != 1 {
		t.Fatalf("schedules after errors: %d", len(list))
	}
	// an orphaned schedule cannot be run
	s.Unregister("core.slow")
	code, body, _ := do(t, srv, "POST", "/api/v1/schedules/"+slow.ID+"/run", "")
	var e apiErr
	decodeInto(t, body, &e)
	if code != 400 || e.Code != "unknown_kind" {
		t.Fatalf("run orphan: %d %s", code, body)
	}
}

// RegisterRoutes with a nil wrapper mounts the handlers unwrapped.
func TestRegisterRoutesNilAdm(t *testing.T) {
	s, _, _ := newTestScheduler(t)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/jobs", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"kinds":[]`) {
		t.Fatalf("GET jobs: %d %s", rec.Code, rec.Body.String())
	}
}
