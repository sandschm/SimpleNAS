package files

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanRel(t *testing.T) {
	cases := map[string]string{
		"":                 "",
		"/":                "",
		"a/b":              "a/b",
		"/abs/../sub":      "sub",
		"sub/../../etc":    "etc",
		"..":               "",
		"../../etc/passwd": "etc/passwd",
		"a\\b":             "a/b",
		"./x/./y/":         "x/y",
	}
	for in, want := range cases {
		if got := cleanRel(in); got != want {
			t.Errorf("cleanRel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRootRefusesSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "escape")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := root.Open("escape/secret"); err == nil {
		t.Fatal("symlink escape must be refused by os.Root")
	} else if mapErr(err) != ErrBadPath && mapErr(err) != ErrNotFound {
		t.Logf("escape error mapped to: %v", mapErr(err))
	}
}
