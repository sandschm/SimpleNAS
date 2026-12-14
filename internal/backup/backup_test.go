package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// fakeRunner records commands and answers slapcat with a fixed LDIF.
type fakeRunner struct {
	calls   [][]string
	slapcat string
	fail    map[string]error
}

func (f *fakeRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if err, ok := f.fail[name]; ok {
		return "", err
	}
	if name == "slapcat" {
		return f.slapcat, nil
	}
	return "", nil
}

func (f *fakeRunner) called(name string) []string {
	for _, c := range f.calls {
		if c[0] == name {
			return c
		}
	}
	return nil
}

func write(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // umask-proof
		t.Fatal(err)
	}
}

// fixture builds a populated etc/state tree and returns Options for it.
func fixture(t *testing.T) (Options, *fakeRunner) {
	t.Helper()
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	st := filepath.Join(root, "state")
	write(t, filepath.Join(etc, "config.yaml"), "state_dir: x\n", 0o600)
	write(t, filepath.Join(etc, "ldap.secret"), "s3cret", 0o600)
	write(t, filepath.Join(etc, "tls", "server.key"), "KEY", 0o600)
	write(t, filepath.Join(etc, "tls", "ca.crt"), "CA", 0o644)
	write(t, filepath.Join(etc, "plugins", "clamav", "token"), "tok", 0o600)
	write(t, filepath.Join(etc, "plugins", "clamav", "data", "huge.db"), "exclude me", 0o644)
	write(t, filepath.Join(st, "shares.json"), `{"shares":[]}`, 0o600)
	write(t, filepath.Join(st, "schema.json"), `{"applied":[]}`, 0o600)
	write(t, filepath.Join(st, "notes.txt"), "not json", 0o600)
	write(t, filepath.Join(st, "plugins", "clamav", "settings.json"), `{"a":1}`, 0o600)
	write(t, filepath.Join(st, "plugins", "clamav", "data", "scan.db"), "exclude me", 0o644)
	write(t, filepath.Join(st, "plugins", "clamav", "other.json"), "exclude me", 0o600)
	write(t, filepath.Join(st, "local-users", "passwd"), "pi:x:1000", 0o600)
	write(t, filepath.Join(st, "runs", "abc.json"), `[]`, 0o600)
	write(t, filepath.Join(st, "backups", "simplenas-backup-old-20200101-000000.tar.gz"), "garbage", 0o600)
	write(t, filepath.Join(st, "update", "status.json"), `{}`, 0o644)
	if err := os.Symlink("config.yaml", filepath.Join(etc, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	fr := &fakeRunner{slapcat: "dn: dc=simplenas,dc=lan\nobjectClass: top\n"}
	now := time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)
	return Options{EtcDir: etc, StateDir: st, OutDir: filepath.Join(root, "out"), Version: "v0.3.0", Reason: "test", Runner: fr, Now: func() time.Time { return now }}, fr
}

func entries(t *testing.T, p string) map[string]*tar.Header {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]*tar.Header{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = h
	}
	return out
}

func TestCreateListRestoreRoundTrip(t *testing.T) {
	o, fr := fixture(t)
	info, err := Create(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "simplenas-backup-v0.3.0-20261214-010203.tar.gz" {
		t.Fatalf("name=%s", info.Name)
	}
	if !NameRe.MatchString(info.Name) {
		t.Fatalf("name does not match NameRe: %s", info.Name)
	}
	st, err := os.Stat(info.Path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode %o", st.Mode().Perm())
	}
	if !info.HasLDAP || info.Reason != "test" || info.Version != "v0.3.0" || !info.Created.Equal(o.Now()) {
		t.Fatalf("info=%+v", info)
	}
	if c := fr.called("slapcat"); strings.Join(c, " ") != "slapcat -n 1" {
		t.Fatalf("slapcat call: %v", c)
	}

	// Contents and exclusions.
	ents := entries(t, info.Path)
	var names []string
	for n := range ents {
		names = append(names, n)
	}
	sort.Strings(names)
	want := []string{
		"etc/simplenas/config.yaml", "etc/simplenas/ldap.secret", "etc/simplenas/plugins/clamav/token",
		"etc/simplenas/tls/ca.crt", "etc/simplenas/tls/server.key",
		"var/lib/simplenas/local-users/passwd", "var/lib/simplenas/plugins/clamav/settings.json",
		"var/lib/simplenas/runs/abc.json", "var/lib/simplenas/schema.json", "var/lib/simplenas/shares.json",
		"ldap.ldif", "meta.json",
	}
	for _, w := range want {
		if _, ok := ents[w]; !ok {
			t.Errorf("missing %s in %v", w, names)
		}
	}
	for _, bad := range []string{
		"etc/simplenas/plugins/clamav/data/huge.db", "etc/simplenas/link.yaml",
		"var/lib/simplenas/plugins/clamav/data/scan.db", "var/lib/simplenas/plugins/clamav/other.json",
		"var/lib/simplenas/notes.txt", "var/lib/simplenas/backups/simplenas-backup-old-20200101-000000.tar.gz",
		"var/lib/simplenas/update/status.json",
	} {
		if _, ok := ents[bad]; ok {
			t.Errorf("unexpected %s", bad)
		}
	}
	if names[0] != "etc/simplenas/config.yaml" && ents["meta.json"] == nil {
		t.Fatal("meta.json missing")
	}
	if ents["etc/simplenas/tls/server.key"].Mode != 0o600 || ents["etc/simplenas/tls/ca.crt"].Mode != 0o644 {
		t.Fatalf("modes not preserved: key=%o crt=%o", ents["etc/simplenas/tls/server.key"].Mode, ents["etc/simplenas/tls/ca.crt"].Mode)
	}

	// List reads meta.
	list, err := List(o.OutDir)
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%v err=%v", list, err)
	}
	if list[0].Name != info.Name || !list[0].HasLDAP || list[0].Reason != "test" || !list[0].Created.Equal(info.Created) || list[0].Size != info.Size {
		t.Fatalf("list[0]=%+v info=%+v", list[0], *info)
	}

	// Restore into fresh roots.
	dst := t.TempDir()
	etc2, st2 := filepath.Join(dst, "etc"), filepath.Join(dst, "state")
	fr2 := &fakeRunner{}
	if err := Restore(context.Background(), info.Path, etc2, st2, false, fr2); err != nil {
		t.Fatal(err)
	}
	check := func(p, content string, mode os.FileMode) {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if string(b) != content {
			t.Fatalf("%s: content %q", p, b)
		}
		fi, _ := os.Stat(p)
		if fi.Mode().Perm() != mode {
			t.Fatalf("%s: mode %o want %o", p, fi.Mode().Perm(), mode)
		}
	}
	check(filepath.Join(etc2, "config.yaml"), "state_dir: x\n", 0o600)
	check(filepath.Join(etc2, "tls", "server.key"), "KEY", 0o600)
	check(filepath.Join(etc2, "tls", "ca.crt"), "CA", 0o644)
	check(filepath.Join(etc2, "plugins", "clamav", "token"), "tok", 0o600)
	check(filepath.Join(st2, "shares.json"), `{"shares":[]}`, 0o600)
	check(filepath.Join(st2, "plugins", "clamav", "settings.json"), `{"a":1}`, 0o600)
	check(filepath.Join(st2, "local-users", "passwd"), "pi:x:1000", 0o600)
	check(filepath.Join(st2, "runs", "abc.json"), `[]`, 0o600)
	for _, p := range []string{filepath.Join(etc2, "plugins", "clamav", "data"), filepath.Join(dst, "meta.json"), filepath.Join(dst, "ldap.ldif"), filepath.Join(st2, "notes.txt")} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should not exist", p)
		}
	}
	if len(fr2.calls) != 0 {
		t.Fatalf("restore without --with-ldap ran commands: %v", fr2.calls)
	}

	// Restore with LDAP: slapd stopped, slapadd -n 1 -l FILE, slapd started.
	fr3 := &fakeRunner{}
	if err := Restore(context.Background(), info.Path, etc2, st2, true, fr3); err != nil {
		t.Fatal(err)
	}
	var seq []string
	for _, c := range fr3.calls {
		seq = append(seq, strings.Join(c[:min(len(c), 3)], " "))
	}
	add := fr3.called("slapadd")
	if add == nil || len(add) != 5 || add[1] != "-n" || add[2] != "1" || add[3] != "-l" || !strings.HasSuffix(add[4], ".ldif") {
		t.Fatalf("slapadd call: %v", add)
	}
	if seq[0] != "systemctl stop slapd" || seq[len(seq)-1] != "systemctl start slapd" {
		t.Fatalf("sequence: %v", seq)
	}
}

func TestSlapcatMissing(t *testing.T) {
	o, fr := fixture(t)
	fr.fail = map[string]error{"slapcat": errors.New("exec: \"slapcat\": executable file not found in $PATH")}
	info, err := Create(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if info.HasLDAP {
		t.Fatal("HasLDAP should be false")
	}
	ents := entries(t, info.Path)
	if _, ok := ents["ldap.ldif"]; ok {
		t.Fatal("ldap.ldif must not be present")
	}
	m, err := readMeta(info.Path)
	if err != nil {
		t.Fatal(err)
	}
	if m.HasLDAP || !strings.Contains(m.LDAPNote, "slapcat") {
		t.Fatalf("meta=%+v", m)
	}
	// Restoring with LDAP from such an archive is an error.
	if err := Restore(context.Background(), info.Path, t.TempDir(), t.TempDir(), true, fr); err == nil || !strings.Contains(err.Error(), "no ldap.ldif") {
		t.Fatalf("err=%v", err)
	}
}

func TestPruneKeepsNewest(t *testing.T) {
	o, _ := fixture(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var names []string
	for i := 0; i < 7; i++ {
		tm := base.Add(time.Duration(i) * time.Hour)
		o.Now = func() time.Time { return tm }
		info, err := Create(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, info.Name)
	}
	list, _ := List(o.OutDir)
	if len(list) != 7 || list[0].Name != names[6] || list[6].Name != names[0] {
		t.Fatalf("list order wrong: %v", list)
	}
	removed, err := Prune(o.OutDir, 5)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(removed)
	if strings.Join(removed, ",") != names[0]+","+names[1] {
		t.Fatalf("removed=%v", removed)
	}
	list, _ = List(o.OutDir)
	if len(list) != 5 || list[4].Name != names[2] {
		t.Fatalf("after prune: %v", list)
	}
	if _, err := Prune(o.OutDir, 0); err == nil {
		t.Fatal("keep 0 must be rejected")
	}
	removed, err = Prune(o.OutDir, 10)
	if err != nil || len(removed) != 0 {
		t.Fatalf("prune above count: %v %v", removed, err)
	}
}

// craft writes a tar.gz with the given entries.
func craft(t *testing.T, dir string, hs []tar.Header) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i := range hs {
		h := hs[i]
		body := []byte("x")
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write(body)
		}
	}
	tw.Close()
	gz.Close()
	p := filepath.Join(dir, "simplenas-backup-crafted-00000000-000000.tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRestoreRejectsBadEntries(t *testing.T) {
	cases := []struct {
		name string
		hdr  tar.Header
		msg  string
	}{
		{"dotdot", tar.Header{Typeflag: tar.TypeReg, Name: "etc/simplenas/../../x"}, "traversal"},
		{"leading dotdot", tar.Header{Typeflag: tar.TypeReg, Name: "../x"}, "traversal"},
		{"absolute", tar.Header{Typeflag: tar.TypeReg, Name: "/etc/passwd"}, "absolute"},
		{"outside prefixes", tar.Header{Typeflag: tar.TypeReg, Name: "usr/bin/evil"}, "unexpected entry"},
		{"symlink", tar.Header{Typeflag: tar.TypeSymlink, Name: "etc/simplenas/link", Linkname: "/etc/shadow"}, "unsupported entry type"},
		{"device", tar.Header{Typeflag: tar.TypeChar, Name: "etc/simplenas/dev"}, "unsupported entry type"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			p := craft(t, dir, []tar.Header{
				{Typeflag: tar.TypeReg, Name: "meta.json"},
				c.hdr,
			})
			etc, st := filepath.Join(dir, "etc"), filepath.Join(dir, "state")
			err := Restore(context.Background(), p, etc, st, false, &fakeRunner{})
			if err == nil || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("err=%v want containing %q", err, c.msg)
			}
			if _, err := os.Stat(filepath.Join(dir, "x")); err == nil {
				t.Fatal("escaped file was written")
			}
		})
	}
	// Legitimate entries with odd spelling are normalised.
	dir := t.TempDir()
	p := craft(t, dir, []tar.Header{{Typeflag: tar.TypeReg, Name: "./etc/simplenas/./ok.txt"}})
	if err := Restore(context.Background(), p, filepath.Join(dir, "etc"), filepath.Join(dir, "state"), false, &fakeRunner{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "etc", "ok.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestListIgnoresForeignFilesAndBadArchives(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "notes.txt"), "x", 0o600)
	write(t, filepath.Join(dir, "simplenas-backup-broken-20260101-000000.tar.gz"), "not a tarball", 0o600)
	list, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Version != "" || list[0].Size != int64(len("not a tarball")) {
		t.Fatalf("list=%+v", list)
	}
	if _, err := List(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("missing dir should be empty, not error: %v", err)
	}
	if err := Delete(dir, "../etc/passwd"); !errors.Is(err, ErrBadName) {
		t.Fatalf("Delete bad name: %v", err)
	}
	if err := Delete(dir, "simplenas-backup-none-20260101-000000.tar.gz"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete missing: %v", err)
	}
}

func TestJobs(t *testing.T) {
	o, _ := fixture(t)
	jobs := Jobs(o)
	if len(jobs) != 2 || jobs[0].Kind.Kind != KindBackup || jobs[1].Kind.Kind != KindPrune {
		t.Fatalf("jobs=%v", jobs)
	}
	for _, j := range jobs {
		if j.Kind.Label["de"] == "" || j.Kind.Label["en"] == "" || j.Kind.Source != "core" {
			t.Fatalf("kind %s incomplete: %+v", j.Kind.Kind, j.Kind)
		}
	}
	var logs []string
	logf := func(s string) { logs = append(logs, s) }
	msg, err := jobs[0].Handler(context.Background(), json.RawMessage(`{"reason":"nightly"}`), logf)
	if err != nil || !strings.HasPrefix(msg, "created simplenas-backup-") {
		t.Fatalf("backup job: %q %v", msg, err)
	}
	list, _ := List(o.OutDir)
	if len(list) != 1 || list[0].Reason != "nightly" {
		t.Fatalf("list=%+v", list)
	}
	// Default reason when params are empty.
	o.Now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	if _, err := Jobs(o)[0].Handler(context.Background(), nil, logf); err != nil {
		t.Fatal(err)
	}
	list, _ = List(o.OutDir)
	if list[0].Reason != "scheduled" {
		t.Fatalf("default reason: %+v", list[0])
	}
	msg, err = jobs[1].Handler(context.Background(), json.RawMessage(`{"keep":1}`), logf)
	if err != nil || !strings.HasPrefix(msg, "removed 1 backup") {
		t.Fatalf("prune job: %q %v", msg, err)
	}
	if _, err := jobs[1].Handler(context.Background(), json.RawMessage(`{"keep":"many"}`), logf); err == nil {
		t.Fatal("bad params should fail")
	}
}

func TestCLI(t *testing.T) {
	o, _ := fixture(t)
	var out bytes.Buffer
	if rc := CLI(context.Background(), o, nil, &out); rc != 2 {
		t.Fatalf("no args rc=%d", rc)
	}
	out.Reset()
	if rc := CLI(context.Background(), o, []string{"create", "--reason", "update"}, &out); rc != 0 {
		t.Fatalf("create rc=%d out=%s", rc, out.String())
	}
	path := strings.TrimSpace(out.String())
	if !strings.HasPrefix(path, o.OutDir) || !strings.HasSuffix(path, ".tar.gz") {
		t.Fatalf("create output: %q", path)
	}
	out.Reset()
	if rc := CLI(context.Background(), o, []string{"list"}, &out); rc != 0 || !strings.Contains(out.String(), "update") {
		t.Fatalf("list rc=%d out=%s", rc, out.String())
	}
	// --out overrides the directory.
	alt := filepath.Join(t.TempDir(), "alt")
	out.Reset()
	if rc := CLI(context.Background(), o, []string{"create", "--out", alt}, &out); rc != 0 || !strings.HasPrefix(strings.TrimSpace(out.String()), alt) {
		t.Fatalf("create --out rc=%d out=%s", rc, out.String())
	}
	dst := t.TempDir()
	o2 := o
	o2.EtcDir, o2.StateDir = filepath.Join(dst, "etc"), filepath.Join(dst, "state")
	out.Reset()
	if rc := CLI(context.Background(), o2, []string{"restore", filepath.Base(path)}, &out); rc != 0 {
		t.Fatalf("restore rc=%d out=%s", rc, out.String())
	}
	if _, err := os.Stat(filepath.Join(o2.EtcDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if rc := CLI(context.Background(), o, []string{"prune", "--keep", "1"}, &out); rc != 0 {
		t.Fatalf("prune rc=%d out=%s", rc, out.String())
	}
	out.Reset()
	if rc := CLI(context.Background(), o, []string{"bogus"}, &out); rc != 2 {
		t.Fatalf("bogus rc=%d", rc)
	}
	out.Reset()
	if rc := CLI(context.Background(), o, []string{"restore"}, &out); rc != 2 {
		t.Fatalf("restore without file rc=%d", rc)
	}
}

func TestHTTP(t *testing.T) {
	o, _ := fixture(t)
	// Every call gets its own second so that archive names never collide.
	tick := 0
	o.Now = func() time.Time { tick++; return time.Date(2026, 12, 14, 1, 2, tick, 0, time.UTC) }
	mux := http.NewServeMux()
	wrapped := 0
	adm := func(h http.HandlerFunc) http.HandlerFunc {
		wrapped++
		return h
	}
	RegisterRoutes(mux, adm, o)
	if wrapped != 4 {
		t.Fatalf("expected 4 admin routes, got %d", wrapped)
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	do := func(method, path, body string) (*http.Response, []byte) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rd)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}

	resp, b := do("GET", "/api/v1/system/backups", "")
	if resp.StatusCode != 200 || strings.TrimSpace(string(b)) != `{"backups":[]}` {
		t.Fatalf("empty list: %d %s", resp.StatusCode, b)
	}
	resp, b = do("POST", "/api/v1/system/backups", `{"reason":"from ui"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d %s", resp.StatusCode, b)
	}
	var info Info
	if err := json.Unmarshal(b, &info); err != nil || info.Reason != "from ui" || !NameRe.MatchString(info.Name) {
		t.Fatalf("create body: %s (%v)", b, err)
	}
	// Empty body is fine (reason defaults to manual).
	resp, b = do("POST", "/api/v1/system/backups", "")
	if resp.StatusCode != 201 || !strings.Contains(string(b), `"reason":"manual"`) {
		t.Fatalf("create empty body: %d %s", resp.StatusCode, b)
	}
	resp, _ = do("POST", "/api/v1/system/backups", `{"bogus":1}`)
	if resp.StatusCode != 400 {
		t.Fatalf("unknown field: %d", resp.StatusCode)
	}
	resp, b = do("GET", "/api/v1/system/backups", "")
	var list struct{ Backups []Info }
	if err := json.Unmarshal(b, &list); err != nil || len(list.Backups) != 2 {
		t.Fatalf("list: %d %s", resp.StatusCode, b)
	}
	resp, b = do("GET", "/api/v1/system/backups/"+info.Name, "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/gzip" || int64(len(b)) != info.Size {
		t.Fatalf("download: %d %s len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(b))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, info.Name) {
		t.Fatalf("content-disposition: %s", cd)
	}
	// The download is a readable archive.
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if h, err := tar.NewReader(gz).Next(); err != nil || h.Name != "meta.json" {
		t.Fatalf("downloaded archive: %v %v", h, err)
	}
	for _, bad := range []string{"evil.tar.gz", "simplenas-backup-x.tar.gz%2F..%2Fy", "simplenas-backup-a;b.tar.gz"} {
		resp, _ = do("GET", "/api/v1/system/backups/"+bad, "")
		if resp.StatusCode != 400 && resp.StatusCode != 404 {
			t.Fatalf("%s: %d", bad, resp.StatusCode)
		}
	}
	resp, _ = do("GET", "/api/v1/system/backups/simplenas-backup-none-20260101-000000.tar.gz", "")
	if resp.StatusCode != 404 {
		t.Fatalf("missing: %d", resp.StatusCode)
	}
	resp, _ = do("DELETE", "/api/v1/system/backups/"+info.Name, "")
	if resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	resp, _ = do("DELETE", "/api/v1/system/backups/"+info.Name, "")
	if resp.StatusCode != 404 {
		t.Fatalf("delete twice: %d", resp.StatusCode)
	}
	resp, _ = do("DELETE", "/api/v1/system/backups/..", "")
	if resp.StatusCode != 400 && resp.StatusCode != 404 && resp.StatusCode != 301 {
		t.Fatalf("delete traversal: %d", resp.StatusCode)
	}
}

func TestArchiveNameSanitises(t *testing.T) {
	tm := time.Date(2026, 12, 14, 1, 2, 3, 0, time.UTC)
	cases := map[string]string{
		"v0.3.0":          "simplenas-backup-v0.3.0-20261214-010203.tar.gz",
		"":                "simplenas-backup-dev-20261214-010203.tar.gz",
		"v0.2.0-4-gabc/x": "simplenas-backup-v0.2.0-4-gabc-x-20261214-010203.tar.gz",
	}
	for in, want := range cases {
		if got := ArchiveName(in, tm); got != want || !NameRe.MatchString(got) {
			t.Errorf("%q: got %s want %s", in, got, want)
		}
	}
	for n, want := range map[int64]string{10: "10 B", 2048: "2.0 KiB", 5 << 20: "5.0 MiB"} {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d)=%s", n, got)
		}
	}
	_ = fmt.Sprint
}
