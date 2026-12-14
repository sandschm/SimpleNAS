package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"simplenas/internal/config"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	cfg := config.Default()
	cfg.StateDir = t.TempDir()
	cfg.Storage.UnitDir = t.TempDir()
	return New(cfg, "v0.3.0-test", slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestPublicInfoAndHeaders(t *testing.T) {
	s := testServer(t)
	h := s.routes()
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/public/info")
	if err != nil {
		t.Fatal(err)
	}
	var info map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	if info["version"] != "v0.3.0-test" || info["maintenance"] != nil || len(info["protocols"].([]any)) != 1 {
		t.Fatalf("public info: %v", info)
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("api frame header: %q", resp.Header.Get("X-Frame-Options"))
	}
	resp, _ = http.Get(srv.URL + "/api/v1/public/update")
	var pu map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&pu)
	resp.Body.Close()
	if resp.StatusCode != 200 || pu["current"] != "v0.3.0-test" || pu["status"].(map[string]any)["phase"] != "idle" {
		t.Fatalf("public update: %d %v", resp.StatusCode, pu)
	}
	s.SetMaintenance("upgrade_required")
	resp, _ = http.Get(srv.URL + "/api/v1/public/info")
	_ = json.NewDecoder(resp.Body).Decode(&info)
	resp.Body.Close()
	if info["maintenance"] != "upgrade_required" {
		t.Fatalf("maintenance: %v", info)
	}

	// plugin UI paths may be framed by the SPA, everything else may not
	resp, _ = http.Get(srv.URL + "/plugins/example/ui/index.html")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("plugin ui without session: %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Errorf("plugin ui frame header: %q", resp.Header.Get("X-Frame-Options"))
	}
	resp, _ = http.Get(srv.URL + "/")
	resp.Body.Close()
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("spa frame header: %q", resp.Header.Get("X-Frame-Options"))
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if csp == "" || !contains(csp, "frame-src 'self'") {
		t.Errorf("spa csp must allow same-origin frames: %q", csp)
	}

	// the new API families require a session
	for _, p := range []string{"/api/v1/plugins", "/api/v1/schedules", "/api/v1/jobs", "/api/v1/plugins/example/api/status"} {
		resp, _ = http.Get(srv.URL + p)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without session: %d", p, resp.StatusCode)
		}
	}
	resp, _ = http.Get(srv.URL + "/api/v1/nope")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown api: %d", resp.StatusCode)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestComposeUpdateRouteAndJob(t *testing.T) {
	s := testServer(t)
	s.registerJobs()
	found := false
	for _, k := range s.sched.Kinds() {
		if k.Kind == "core.compose-update" {
			found = true
			if len(k.Params) != 2 || k.Params[0].Key != "project" || !k.Params[0].Required || k.Params[1].Key != "prune" {
				t.Errorf("compose-update params: %+v", k.Params)
			}
		}
	}
	if !found {
		t.Fatal("core.compose-update is not registered")
	}
	srv := httptest.NewServer(s.routes())
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/v1/docker/projects/test/update", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("compose update without session: %d", resp.StatusCode)
	}
	// deploying, removing and the image functions need a session as well
	for _, rt := range [][2]string{
		{"POST", "/api/v1/docker/projects"}, {"GET", "/api/v1/docker/projects/test/compose"}, {"PUT", "/api/v1/docker/projects/test/compose"},
		{"DELETE", "/api/v1/docker/projects/test"}, {"GET", "/api/v1/docker/images"}, {"POST", "/api/v1/docker/images/prune"},
		{"DELETE", "/api/v1/docker/images/sha256:abc"},
	} {
		req, _ := http.NewRequest(rt[0], srv.URL+rt[1], nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s without session: %d", rt[0], rt[1], resp.StatusCode)
		}
	}
}
