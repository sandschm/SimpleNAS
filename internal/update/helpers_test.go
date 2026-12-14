package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// entry describes one member of a crafted tar.gz.
type entry struct {
	name string
	typ  byte
	body string
	link string
	mode int64
}

func dir(name string) entry { return entry{name: name, typ: tar.TypeDir, mode: 0o755} }
func file(name, body string) entry {
	return entry{name: name, typ: tar.TypeReg, body: body, mode: 0o644}
}
func exe(name, body string) entry {
	return entry{name: name, typ: tar.TypeReg, body: body, mode: 0o755}
}
func symlink(name, target string) entry {
	return entry{name: name, typ: tar.TypeSymlink, link: target, mode: 0o777}
}

// tarGz builds an archive in memory.
func tarGz(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Linkname: e.link, ModTime: time.Unix(0, 0), Format: tar.FormatPAX}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeTemp(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func sha(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// packageFor builds a release package for version with a stub install.sh.
func packageFor(t *testing.T, version string) []byte {
	t.Helper()
	root := "simplenas-" + version
	return tarGz(t,
		dir(root+"/"),
		exe(root+"/simplenas", "#!/bin/sh\necho "+version+"\n"),
		exe(root+"/install.sh", "#!/usr/bin/env bash\necho installer\n"),
		exe(root+"/uninstall.sh", "#!/usr/bin/env bash\n"),
		dir(root+"/scripts/"),
		file(root+"/scripts/simplenas.service", "[Unit]\n"),
		file(root+"/VERSION", version+"\n"),
		file(root+"/README.md", "# SimpleNAS\n"),
	)
}

// ghRel is the GitHub release object the fixture serves. Assets maps the
// asset name to the key under which the fixture serves its bytes.
type ghRel struct {
	Tag        string
	Draft      bool
	Prerelease bool
	Body       string
	Assets     map[string]string
	Published  time.Time
}

// fixture is an httptest server that mimics the GitHub releases API and
// serves assets from a map.
type fixture struct {
	srv      *httptest.Server
	mu       sync.Mutex
	releases []ghRel
	files    map[string][]byte
	hits     map[string]int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{files: map[string][]byte{}, hits: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/owner/repo/releases", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.hits["releases"]++
		var out []map[string]any
		for _, rel := range f.releases {
			var assets []map[string]any
			for name, key := range rel.Assets {
				assets = append(assets, map[string]any{"name": name, "browser_download_url": f.srv.URL + "/dl/" + key, "size": len(f.files[key])})
			}
			pub := rel.Published
			if pub.IsZero() {
				pub = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
			}
			out = append(out, map[string]any{
				"tag_name": rel.Tag, "name": "SimpleNAS " + rel.Tag, "draft": rel.Draft, "prerelease": rel.Prerelease,
				"published_at": pub.Format(time.RFC3339), "body": rel.Body, "html_url": "https://github.com/owner/repo/releases/tag/" + rel.Tag,
				"assets": assets,
			})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/dl/")
		f.hits[name]++
		data, ok := f.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// release adds a release whose package and SHA256SUMS are generated.
func (f *fixture) release(t *testing.T, tag, body string, prerelease bool) {
	t.Helper()
	pkg := packageFor(t, tag)
	name := AssetName(tag, "arm64")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[name] = pkg
	sumsKey := "SHA256SUMS-" + tag
	f.files[sumsKey] = []byte(fmt.Sprintf("%s  %s\n%s  simplenas_%s_linux-amd64.tar.gz\n", sha(pkg), name, sha([]byte("other")), tag))
	f.releases = append([]ghRel{{Tag: tag, Body: body, Prerelease: prerelease, Assets: map[string]string{name: name, SumsName: sumsKey}}}, f.releases...)
}

// corrupt replaces the served package of tag so that its checksum fails.
func (f *fixture) corrupt(tag string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[AssetName(tag, "arm64")] = append(f.files[AssetName(tag, "arm64")], 'x')
}

// fakeRunner records commands; "systemctl is-active" answers with active.
type fakeRunner struct {
	mu     sync.Mutex
	calls  [][]string
	active string // output of systemctl is-active
	fail   error  // error for systemd-run
	onRun  func(args []string)
}

func (r *fakeRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	r.mu.Lock()
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	hook := r.onRun
	r.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	if name == "systemctl" && len(args) >= 2 && args[0] == "is-active" {
		if r.active == "" || r.active == "inactive" {
			return "inactive\n", fmt.Errorf("exit status 3")
		}
		return r.active + "\n", nil
	}
	if name == "systemd-run" && r.fail != nil {
		return "", r.fail
	}
	return "", nil
}

func (r *fakeRunner) find(name string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if c[0] == name {
			return c
		}
	}
	return nil
}
