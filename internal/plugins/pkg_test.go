package plugins

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name, content, link string
	typ                 byte
	mode                int64
}

func writeTar(t *testing.T, path string, entries []entry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: e.mode, Linkname: e.link}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.content))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.content)); err != nil {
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
	f.Close()
}

const testManifest = `{"id":"example","name":"Example","version":"0.1.0","protocol":1,"exec":"bin/example",
 "ui":{"mode":"iframe"},"settings":[{"key":"greeting","type":"string","label":{"en":"Greeting"},"default":"hi"}]}`

func goodEntries() []entry {
	return []entry{
		{name: "example/", typ: tar.TypeDir, mode: 0o755},
		{name: "example/plugin.json", content: testManifest},
		{name: "example/bin/", typ: tar.TypeDir, mode: 0o755},
		{name: "example/bin/example", content: "#!/bin/sh\necho hi\n", mode: 0o755},
		{name: "example/ui/index.html", content: "<html></html>"},
		{name: "example/ui/link.html", typ: tar.TypeSymlink, link: "index.html"},
	}
}

func TestExtractGood(t *testing.T) {
	dir := t.TempDir()
	pkg := filepath.Join(dir, "p.tar.gz")
	writeTar(t, pkg, goodEntries())
	m, err := Inspect(pkg)
	if err != nil || m.ID != "example" {
		t.Fatalf("inspect: %v %+v", err, m)
	}
	out, m2, err := Extract(pkg, filepath.Join(dir, "lib"))
	if err != nil {
		t.Fatal(err)
	}
	if out != filepath.Join(dir, "lib", "example.new") || m2.ID != "example" {
		t.Fatalf("out=%s", out)
	}
	st, err := os.Stat(filepath.Join(out, "bin", "example"))
	if err != nil || st.Mode()&0o111 == 0 {
		t.Fatalf("exec bit: %v %v", err, st)
	}
	if _, err := os.Stat(filepath.Join(out, "ui", "index.html")); err != nil {
		t.Fatal(err)
	}
	if l, err := os.Readlink(filepath.Join(out, "ui", "link.html")); err != nil || l != "index.html" {
		t.Fatalf("symlink: %v %q", err, l)
	}
	// a second extraction replaces the stale .new dir
	if _, _, err := Extract(pkg, filepath.Join(dir, "lib")); err != nil {
		t.Fatal(err)
	}
	// ./ prefixed entries are accepted too
	prefixed := goodEntries()
	for i := range prefixed {
		prefixed[i].name = "./" + prefixed[i].name
	}
	writeTar(t, pkg, prefixed)
	if _, err := Inspect(pkg); err != nil {
		t.Fatalf("./ prefix: %v", err)
	}
	// the .sha256 helpers
	sum, err := SHA256File(pkg)
	if err != nil || len(sum) != 64 {
		t.Fatal(err)
	}
	if err := VerifySHA256(pkg, strings.ToUpper(sum)+"  p.tar.gz"); err != nil {
		t.Errorf("sha256sum line format: %v", err)
	}
	if err := VerifySHA256(pkg, strings.Repeat("0", 64)); !errors.Is(err, ErrBadPackage) {
		t.Errorf("mismatch: %v", err)
	}
	if err := VerifySHA256(pkg, "abc"); !errors.Is(err, ErrBadPackage) {
		t.Errorf("short digest: %v", err)
	}
}

func TestExtractBad(t *testing.T) {
	dir := t.TempDir()
	cases := map[string][]entry{
		"traversal":        append(goodEntries(), entry{name: "example/../../etc/x", content: "x"}),
		"two roots":        append(goodEntries(), entry{name: "other/plugin.json", content: testManifest}),
		"root != id":       {{name: "wrong/plugin.json", content: testManifest}, {name: "wrong/bin/example", content: "x"}},
		"no manifest":      {{name: "example/bin/example", content: "x"}},
		"bad manifest":     {{name: "example/plugin.json", content: "{"}, {name: "example/bin/example", content: "x"}},
		"missing exec":     {{name: "example/plugin.json", content: testManifest}, {name: "example/ui/index.html", content: "x"}},
		"missing ui entry": {{name: "example/plugin.json", content: testManifest}, {name: "example/bin/example", content: "x"}},
		"symlink escape":   append(goodEntries(), entry{name: "example/evil", typ: tar.TypeSymlink, link: "../../etc/passwd"}),
		"abs symlink":      append(goodEntries(), entry{name: "example/evil", typ: tar.TypeSymlink, link: "/etc/passwd"}),
		"device":           append(goodEntries(), entry{name: "example/dev", typ: tar.TypeChar}),
		"exec is dir":      {{name: "example/plugin.json", content: testManifest}, {name: "example/bin/example/", typ: tar.TypeDir}, {name: "example/ui/index.html", content: "x"}},
	}
	for name, entries := range cases {
		pkg := filepath.Join(dir, name+".tar.gz")
		writeTar(t, pkg, entries)
		_, _, err := Extract(pkg, filepath.Join(dir, "lib-"+name))
		if err == nil {
			t.Errorf("%s: expected error", name)
			continue
		}
		if _, statErr := os.Stat(filepath.Join(dir, "lib-"+name, "example.new")); statErr == nil {
			t.Errorf("%s: partial extraction left behind", name)
		}
	}
	if _, err := Inspect(filepath.Join(dir, "missing.tar.gz")); err == nil {
		t.Error("missing file")
	}
	notGz := filepath.Join(dir, "plain.tar.gz")
	_ = os.WriteFile(notGz, []byte("hello"), 0o644)
	if _, err := Inspect(notGz); !errors.Is(err, ErrBadPackage) {
		t.Errorf("not gzip: %v", err)
	}
}
