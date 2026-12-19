package pluginsdk

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"simplenas/pkg/pluginapi"
)

type fake struct {
	settings map[string]any
	installs int
	events   []pluginapi.Event
}

func (f *fake) Manifest() pluginapi.Manifest {
	return pluginapi.Manifest{ID: "fake", Name: "Fake", Version: "0.1.0", Protocol: 1, Exec: "bin/fake",
		Jobs: []pluginapi.Job{{Kind: "hello", Label: pluginapi.Text{"en": "Hello"}}}}
}
func (f *fake) Health(ctx context.Context) pluginapi.Health { return pluginapi.Health{} }
func (f *fake) ApplySettings(ctx context.Context, s map[string]any) error {
	if s["bad"] == true {
		return &pluginapi.FieldError{Field: "bad", Msg: "not allowed"}
	}
	f.settings = s
	return nil
}
func (f *fake) Install(ctx context.Context, log Logf) error {
	f.installs++
	log("installed %d", f.installs)
	return nil
}
func (f *fake) Uninstall(ctx context.Context, purge bool, log Logf) error {
	if purge {
		return errors.New("cannot purge")
	}
	return nil
}
func (f *fake) ShareConfig(ctx context.Context, sh pluginapi.ShareInfo, o map[string]any) ([]string, error) {
	if o["scan"] == true {
		return []string{"vfs objects = virusfilter"}, nil
	}
	return nil, nil
}
func (f *fake) HandleEvent(ctx context.Context, ev pluginapi.Event) error {
	f.events = append(f.events, ev)
	return nil
}
func (f *fake) RunJob(ctx context.Context, kind string, p map[string]any, log Logf) (string, error) {
	log("running %s", kind)
	if p["fail"] == true {
		return "boom", errors.New("failed hard")
	}
	return "done", nil
}
func (f *fake) Dashboard(ctx context.Context) pluginapi.DashboardTile {
	return pluginapi.DashboardTile{Status: pluginapi.HealthOK, Items: []pluginapi.DashboardItem{{Label: pluginapi.Text{"en": "Runs"}, Value: pluginapi.Plain("3")}}}
}
func (f *fake) API() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, admin, groups := Identity(r)
		_ = json.NewEncoder(w).Encode(map[string]any{"path": r.URL.Path, "user": u, "admin": admin, "groups": groups})
	})
}

func call(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string) (int, map[string]any) {
	t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rd)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if rec.Body.Len() > 0 {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
	}
	return rec.Code, out
}

func TestHandler(t *testing.T) {
	f := &fake{}
	h := Handler(f, Env{})

	if code, out := call(t, h, "GET", "/v1/manifest", nil, nil); code != 200 || out["id"] != "fake" {
		t.Fatalf("manifest: %d %v", code, out)
	}
	if code, out := call(t, h, "GET", "/v1/health", nil, nil); code != 200 || out["status"] != "ok" {
		t.Fatalf("health default status: %d %v", code, out)
	}
	if code, _ := call(t, h, "PUT", "/v1/settings", map[string]any{"a": 1}, nil); code != 204 || f.settings["a"] != float64(1) {
		t.Fatalf("settings: %d %v", code, f.settings)
	}
	if code, out := call(t, h, "PUT", "/v1/settings", map[string]any{"bad": true}, nil); code != 400 || out["field"] != "bad" {
		t.Fatalf("settings reject: %d %v", code, out)
	}
	if code, out := call(t, h, "POST", "/v1/lifecycle/install", nil, nil); code != 200 || out["ok"] != true || !strings.Contains(out["log"].(string), "installed 1") {
		t.Fatalf("install: %d %v", code, out)
	}
	if code, _ := call(t, h, "POST", "/v1/lifecycle/uninstall", pluginapi.UninstallRequest{Purge: false}, nil); code != 200 {
		t.Fatalf("uninstall: %d", code)
	}
	if code, out := call(t, h, "POST", "/v1/lifecycle/uninstall", pluginapi.UninstallRequest{Purge: true}, nil); code != 500 || out["code"] != "uninstall_failed" {
		t.Fatalf("uninstall purge: %d %v", code, out)
	}
	if code, out := call(t, h, "POST", "/v1/hooks/share-config", pluginapi.ShareConfigRequest{Options: map[string]any{"scan": true}}, nil); code != 200 || len(out["smb"].([]any)) != 1 {
		t.Fatalf("share-config: %d %v", code, out)
	}
	if code, out := call(t, h, "POST", "/v1/hooks/share-config", pluginapi.ShareConfigRequest{}, nil); code != 200 || len(out["smb"].([]any)) != 0 {
		t.Fatalf("share-config empty must be [] not null: %d %v", code, out)
	}
	if code, _ := call(t, h, "POST", "/v1/events", pluginapi.Event{Type: "share.changed"}, nil); code != 204 || len(f.events) != 1 {
		t.Fatalf("events: %d", code)
	}
	if code, out := call(t, h, "POST", "/v1/jobs/run", pluginapi.JobRunRequest{Kind: "hello", RunID: "r1"}, nil); code != 200 || out["ok"] != true || out["message"] != "done" || !strings.Contains(out["log"].(string), "running hello") {
		t.Fatalf("job: %d %v", code, out)
	}
	if code, out := call(t, h, "POST", "/v1/jobs/run", pluginapi.JobRunRequest{Kind: "hello", Params: map[string]any{"fail": true}}, nil); code != 200 || out["ok"] != false || out["message"] != "boom: failed hard" {
		t.Fatalf("job fail: %d %v", code, out)
	}
	if code, out := call(t, h, "POST", "/v1/jobs/run", pluginapi.JobRunRequest{Kind: "nope"}, nil); code != 404 || out["code"] != "unknown_kind" {
		t.Fatalf("job unknown: %d %v", code, out)
	}
	code, out := call(t, h, "GET", "/v1/api/status?x=1", nil, map[string]string{pluginapi.HeaderUser: "alice", pluginapi.HeaderAdmin: "true", pluginapi.HeaderGroups: "a,b"})
	if code != 200 || out["path"] != "/status" || out["user"] != "alice" || out["admin"] != true || len(out["groups"].([]any)) != 2 {
		t.Fatalf("api: %d %v", code, out)
	}
	if code, out := call(t, h, "GET", "/v1/dashboard", nil, nil); code != 200 || out["status"] != "ok" || len(out["items"].([]any)) != 1 || out["items"].([]any)[0].(map[string]any)["value"].(map[string]any)["en"] != "3" {
		t.Fatalf("dashboard: %d %v", code, out)
	}
	if code, out := call(t, h, "GET", "/v1/nothing", nil, nil); code != 404 || out["code"] != "not_found" {
		t.Fatalf("unknown: %d %v", code, out)
	}
	if code, out := call(t, h, "PUT", "/v1/settings", nil, nil); code != 204 {
		t.Fatalf("empty settings body should be accepted as nil: %d %v", code, out)
	}
	req := httptest.NewRequest("PUT", "/v1/settings", strings.NewReader("{bad json"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("bad json: %d", rec.Code)
	}
}

type minimal struct{}

func (minimal) Manifest() pluginapi.Manifest            { return pluginapi.Manifest{ID: "m"} }
func (minimal) Health(context.Context) pluginapi.Health { return pluginapi.Health{Status: "ok"} }

func TestHandlerWithoutOptionalInterfaces(t *testing.T) {
	h := Handler(minimal{}, Env{})
	if code, _ := call(t, h, "PUT", "/v1/settings", map[string]any{"a": 1}, nil); code != 204 {
		t.Fatal("settings should be accepted")
	}
	if code, out := call(t, h, "POST", "/v1/lifecycle/install", nil, nil); code != 200 || out["ok"] != true {
		t.Fatal("install should be a no-op")
	}
	if code, out := call(t, h, "POST", "/v1/hooks/share-config", pluginapi.ShareConfigRequest{}, nil); code != 200 || len(out["smb"].([]any)) != 0 {
		t.Fatal("share-config should return empty list")
	}
	if code, _ := call(t, h, "POST", "/v1/events", pluginapi.Event{Type: "x"}, nil); code != 204 {
		t.Fatal("events should be accepted")
	}
	if code, out := call(t, h, "POST", "/v1/jobs/run", pluginapi.JobRunRequest{Kind: "x"}, nil); code != 404 || out["code"] != "unknown_kind" {
		t.Fatal("jobs should be unknown")
	}
	if code, out := call(t, h, "GET", "/v1/api/x", nil, nil); code != 404 || out["code"] != "not_found" {
		t.Fatal("api should be not found")
	}
	if code, out := call(t, h, "GET", "/v1/dashboard", nil, nil); code != 404 || out["code"] != "not_found" {
		t.Fatal("dashboard should be not found")
	}
}

func TestServeOnAndHost(t *testing.T) {
	dir := t.TempDir()
	env := Env{PluginID: "fake", Socket: dir + "/p.sock", DataDir: dir + "/data", Protocol: 1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- ServeOn(ctx, env, &fake{}) }()

	// a fake core serving the core API on a unix socket, checking the token
	coreSock := dir + "/core.sock"
	core := http.NewServeMux()
	core.HandleFunc("GET /plugin/v1/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			_ = json.NewEncoder(w).Encode(pluginapi.ErrorBody{Error: "bad token", Code: "unauthorized"})
			return
		}
		_ = json.NewEncoder(w).Encode(pluginapi.Info{CoreVersion: "v9.9.9", PluginID: "fake", Locale: "de", Protocol: 1})
	})
	core.HandleFunc("POST /plugin/v1/packages", func(w http.ResponseWriter, r *http.Request) {
		var req pluginapi.PackagesRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(pluginapi.PackagesResponse{Installed: req.Packages, Already: []string{}})
	})
	core.HandleFunc("POST /plugin/v1/shares/apply", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	coreSrv := httptest.NewUnstartedServer(core)
	ln, err := listenUnix(coreSock)
	if err != nil {
		t.Fatal(err)
	}
	coreSrv.Listener = ln
	coreSrv.Start()
	defer coreSrv.Close()

	host := NewHost(Env{CoreSocket: coreSock, Token: "tok"})
	info, err := host.Info(ctx)
	if err != nil || info.CoreVersion != "v9.9.9" {
		t.Fatalf("info: %v %+v", err, info)
	}
	resp, err := host.InstallPackages(ctx, "a", "b")
	if err != nil || len(resp.Installed) != 2 {
		t.Fatalf("packages: %v %+v", err, resp)
	}
	if err := host.ApplyShares(ctx); err != nil {
		t.Fatalf("apply: %v", err)
	}
	bad := NewHost(Env{CoreSocket: coreSock, Token: "wrong"})
	_, err = bad.Info(ctx)
	var he *HostError
	if !errors.As(err, &he) || he.Status != 401 || he.Body.Code != "unauthorized" {
		t.Fatalf("expected HostError 401, got %v", err)
	}

	// the plugin socket serves the protocol
	c := unixClient(env.Socket)
	r, err := c.Get("http://plugin/v1/manifest")
	for i := 0; err != nil && i < 100; i++ { // ServeOn may not listen yet
		time.Sleep(20 * time.Millisecond)
		r, err = c.Get("http://plugin/v1/manifest")
	}
	if err != nil {
		t.Fatal(err)
	}
	var m pluginapi.Manifest
	_ = json.NewDecoder(r.Body).Decode(&m)
	r.Body.Close()
	if m.ID != "fake" {
		t.Fatalf("manifest over socket: %+v", m)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeOn: %v", err)
	}
}
