package files

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJoinRefusesEscapes(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "escape")); err != nil {
		t.Fatal(err)
	}
	// ".." beyond the root is clamped to the root, never escapes
	if p, err := join(base, "sub/../../etc"); err != nil || p != filepath.Join(base, "etc") {
		t.Fatalf("got %s %v", p, err)
	}
	if p, err := join(base, "sub/file.txt"); err != nil || p != filepath.Join(base, "sub/file.txt") {
		t.Fatalf("got %s %v", p, err)
	}
	if _, err := join(base, "escape/x"); err == nil {
		t.Fatal("symlink escape must be refused")
	}
	if p, err := join(base, ""); err != nil || p != base {
		t.Fatalf("root join failed: %s %v", p, err)
	}
	if p, err := join(base, "/abs/../sub"); err != nil || p != filepath.Join(base, "sub") {
		t.Fatalf("got %s %v", p, err)
	}
}
