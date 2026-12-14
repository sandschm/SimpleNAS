package update

import (
	"archive/tar"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSHA256SUMS(t *testing.T) {
	in := strings.Join([]string{
		"# comment",
		"",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  simplenas_v0.3.0_linux-arm64.tar.gz",
		"ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef0123456789 *./simplenas_v0.3.0_linux-amd64.tar.gz",
		"short  nope.tar.gz",
		"zzzz456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  bad-hex.tar.gz",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  build/with space.tar.gz",
	}, "\n")
	got := ParseSHA256SUMS(strings.NewReader(in))
	if len(got) != 3 {
		t.Fatalf("got %v", got)
	}
	if got["simplenas_v0.3.0_linux-arm64.tar.gz"] != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Fatalf("arm64: %v", got)
	}
	if got["simplenas_v0.3.0_linux-amd64.tar.gz"] != strings.ToLower("ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef0123456789") {
		t.Fatalf("amd64: %v", got)
	}
	if _, ok := got["with space.tar.gz"]; !ok {
		t.Fatalf("basename with space: %v", got)
	}
}

func TestVerifySHA256(t *testing.T) {
	base := t.TempDir()
	data := []byte("hello simplenas")
	p := writeTemp(t, base, "x.tar.gz", data)
	if err := VerifySHA256(p, sha(data)); err != nil {
		t.Fatal(err)
	}
	if err := VerifySHA256(p, strings.ToUpper(sha(data))); err != nil {
		t.Fatalf("upper-case digest: %v", err)
	}
	err := VerifySHA256(p, sha([]byte("other")))
	if !errors.Is(err, ErrChecksum) || !strings.Contains(err.Error(), "x.tar.gz") {
		t.Fatalf("mismatch: %v", err)
	}
	if err := VerifySHA256(p, "abc"); !errors.Is(err, ErrChecksum) {
		t.Fatalf("short digest: %v", err)
	}
	if err := VerifySHA256(filepath.Join(base, "missing"), sha(data)); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestExtractHappyPath(t *testing.T) {
	base := t.TempDir()
	pkg := writeTemp(t, base, "pkg.tar.gz", tarGz(t,
		dir("simplenas-v0.3.0/"),
		exe("simplenas-v0.3.0/simplenas", "bin"),
		exe("simplenas-v0.3.0/install.sh", "#!/bin/bash"),
		dir("simplenas-v0.3.0/docs/"),
		file("simplenas-v0.3.0/docs/a.md", "a"),
		symlink("simplenas-v0.3.0/docs/latest.md", "a.md"),
		symlink("simplenas-v0.3.0/link-to-bin", "simplenas"),
		// An implicit directory (no header) must be created on demand.
		file("simplenas-v0.3.0/scripts/simplenas.service", "[Unit]"),
	))
	dst := filepath.Join(base, "out")
	root, err := Extract(pkg, dst, 0)
	if err != nil {
		t.Fatal(err)
	}
	if root != filepath.Join(dst, "simplenas-v0.3.0") {
		t.Fatalf("root=%s", root)
	}
	fi, err := os.Stat(filepath.Join(root, "install.sh"))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("install.sh: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "scripts", "simplenas.service")); string(b) != "[Unit]" {
		t.Fatalf("service file: %q", b)
	}
	if target, err := os.Readlink(filepath.Join(root, "docs", "latest.md")); err != nil || target != "a.md" {
		t.Fatalf("symlink: %q %v", target, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "link-to-bin")); err != nil || string(b) != "bin" {
		t.Fatalf("symlink to bin: %q %v", b, err)
	}
}

func TestExtractRejectsAttacks(t *testing.T) {
	cases := []struct {
		name    string
		entries []entry
		max     int64
		msg     string
	}{
		{"dotdot", []entry{dir("simplenas-v1/"), file("simplenas-v1/../x", "x")}, 0, "traversal"},
		{"leading dotdot", []entry{dir("simplenas-v1/"), file("../x", "x")}, 0, "traversal"},
		{"absolute", []entry{dir("simplenas-v1/"), file("/etc/passwd", "x")}, 0, "refusing entry"},
		{"symlink escape", []entry{dir("simplenas-v1/"), symlink("simplenas-v1/evil", "../../etc")}, 0, "escapes"},
		{"symlink absolute", []entry{dir("simplenas-v1/"), symlink("simplenas-v1/evil", "/etc/shadow")}, 0, "absolute"},
		{"symlink to sibling top", []entry{dir("simplenas-v1/"), symlink("simplenas-v1/evil", "../other")}, 0, "escapes"},
		{"device", []entry{dir("simplenas-v1/"), {name: "simplenas-v1/dev", typ: tar.TypeChar, mode: 0o644}}, 0, "unsupported entry type"},
		{"fifo", []entry{dir("simplenas-v1/"), {name: "simplenas-v1/fifo", typ: tar.TypeFifo, mode: 0o644}}, 0, "unsupported entry type"},
		{"hardlink", []entry{dir("simplenas-v1/"), {name: "simplenas-v1/hl", typ: tar.TypeLink, link: "simplenas-v1/x", mode: 0o644}}, 0, "unsupported entry type"},
		{"oversize", []entry{dir("simplenas-v1/"), file("simplenas-v1/a", strings.Repeat("x", 600)), file("simplenas-v1/b", strings.Repeat("y", 600))}, 1000, "exceeds"},
		{"two top dirs", []entry{dir("simplenas-v1/"), dir("other/"), file("other/x", "x")}, 0, "more than one top-level"},
		{"top-level file", []entry{file("install.sh", "x")}, 0, "not a directory"},
		{"empty", nil, 0, "empty"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := t.TempDir()
			pkg := writeTemp(t, base, "pkg.tar.gz", tarGz(t, c.entries...))
			dst := filepath.Join(base, "out")
			_, err := Extract(pkg, dst, c.max)
			if err == nil || !errors.Is(err, ErrBadArchive) || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("err=%v want ErrBadArchive containing %q", err, c.msg)
			}
			if _, err := os.Stat(filepath.Join(base, "x")); err == nil {
				t.Fatal("file escaped the destination")
			}
		})
	}
	// Not a gzip at all.
	base := t.TempDir()
	p := writeTemp(t, base, "bad.tar.gz", []byte("plain text"))
	if _, err := Extract(p, filepath.Join(base, "out"), 0); !errors.Is(err, ErrBadArchive) {
		t.Fatalf("plain text: %v", err)
	}
}

func TestExtractDoesNotFollowExistingSymlink(t *testing.T) {
	base := t.TempDir()
	dst := filepath.Join(base, "out")
	victim := filepath.Join(base, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Pre-existing link in the destination pointing at a file outside.
	if err := os.MkdirAll(filepath.Join(dst, "simplenas-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dst, "simplenas-v1", "f")); err != nil {
		t.Fatal(err)
	}
	pkg := writeTemp(t, base, "pkg.tar.gz", tarGz(t, dir("simplenas-v1/"), file("simplenas-v1/f", "overwritten")))
	if _, err := Extract(pkg, dst, 0); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("victim overwritten through symlink: %q", b)
	}
}
