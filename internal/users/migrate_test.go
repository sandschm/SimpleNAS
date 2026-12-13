package users

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLocalCandidates(t *testing.T) {
	dir := t.TempDir()
	passwd := writeFile(t, dir, "passwd", `root:x:0:0:root:/root:/bin/bash
daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin
sandro:x:1000:1000:Sandro Schmidt,,,:/home/sandro:/bin/bash
svc:x:1001:1001::/var/lib/svc:/usr/sbin/nologin
nobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin
`)
	shadow := writeFile(t, dir, "shadow", `root:*:19700:0:99999:7:::
sandro:$y$j9T$abc$def:19700:0:99999:7:::
svc:!:19700:0:99999:7:::
`)
	group := writeFile(t, dir, "group", `sudo:x:27:sandro
docker:x:999:sandro,svc
sandro:x:1000:
`)
	defs := writeFile(t, dir, "login.defs", "# comment\nUID_MIN 1000\nUID_MAX 60000\n")

	got, err := localCandidates(passwd, shadow, group, defs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 candidates, got %d: %+v", len(got), got)
	}
	s := got[0]
	if s.Name != "sandro" || s.UID != 1000 || s.GID != 1000 || s.Gecos != "Sandro Schmidt" || s.Home != "/home/sandro" || s.Shell != "/bin/bash" {
		t.Errorf("sandro parsed wrong: %+v", s)
	}
	if s.Hash != "$y$j9T$abc$def" || !s.inGroup("sudo") || !s.inGroup("docker") {
		t.Errorf("sandro hash/groups wrong: %+v", s)
	}
	if s.ShadowLine != "sandro:$y$j9T$abc$def:19700:0:99999:7:::" || s.PasswdLine != "sandro:x:1000:1000:Sandro Schmidt,,,:/home/sandro:/bin/bash" {
		t.Errorf("lines wrong: %q %q", s.PasswdLine, s.ShadowLine)
	}
	if got[1].Name != "svc" || got[1].Hash != "" || got[1].inGroup("sudo") {
		t.Errorf("svc parsed wrong: %+v", got[1])
	}
}

func TestUIDRangeDefaults(t *testing.T) {
	lo, hi := uidRange(filepath.Join(t.TempDir(), "missing"))
	if lo != 1000 || hi != 60000 {
		t.Fatalf("defaults = %d..%d", lo, hi)
	}
}

func TestRecordAndDropLine(t *testing.T) {
	dir := t.TempDir()
	acc := LocalAccount{Name: "sandro", PasswdLine: "sandro:x:1000:1000::/home/sandro:/bin/bash", ShadowLine: "sandro:$6$x:1:0:99999:7:::"}
	for i := 0; i < 2; i++ { // repeated runs replace, not duplicate
		if err := recordLocalLines(dir, acc); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "passwd"))
	if string(data) != acc.PasswdLine+"\n" {
		t.Fatalf("record = %q", data)
	}
	p := writeFile(t, dir, "etcpasswd", "root:x:0:0::/root:/bin/bash\nsandro:x:1000:1000::/home/sandro:/bin/bash\nbob:x:1001:1001::/home/bob:/bin/bash\n")
	if err := dropLine(p, "sandro"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(p)
	if string(data) != "root:x:0:0::/root:/bin/bash\nbob:x:1001:1001::/home/bob:/bin/bash\n" {
		t.Fatalf("after drop = %q", data)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode changed to %o", st.Mode().Perm())
	}
}

func TestForgetLocalRecord(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a", "b"} {
		if err := recordLocalLines(dir, LocalAccount{Name: n, PasswdLine: n + ":x:1:1::/h:/bin/sh", ShadowLine: n + ":$6$x:1:::::"}); err != nil {
			t.Fatal(err)
		}
	}
	forgetLocalRecord(dir, "a")
	data, _ := os.ReadFile(filepath.Join(dir, "shadow"))
	if string(data) != "b:$6$x:1:::::\n" {
		t.Fatalf("shadow record = %q", data)
	}
	forgetLocalRecord(dir, "b")
	data, _ = os.ReadFile(filepath.Join(dir, "passwd"))
	if len(data) != 0 {
		t.Fatalf("record not empty after forgetting all: %q", data)
	}
}
