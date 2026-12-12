package ldap

import (
	"strings"
	"testing"
)

func TestNTHash(t *testing.T) {
	// Well-known test vector: NT hash of "password".
	if got := NTHash("password"); got != "8846F7EAEE8FB117AD06BDD830B7586C" {
		t.Fatalf("NTHash(password) = %s", got)
	}
	if got := NTHash(""); got != "31D6CFE0D16AE931B73C59D7E0C089C0" {
		t.Fatalf("NTHash(empty) = %s", got)
	}
	// Non-ASCII characters must be encoded as UTF-16LE.
	if got := NTHash("pässwörd"); len(got) != 32 || got == NTHash("passwoerd") {
		t.Fatalf("NTHash(unicode) = %s", got)
	}
}

func TestSSHA(t *testing.T) {
	h, err := SSHA("secret")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "{SSHA}") {
		t.Fatalf("missing prefix: %s", h)
	}
	h2, _ := SSHA("secret")
	if h == h2 {
		t.Fatal("salt not random")
	}
}

func TestSIDAndRIDs(t *testing.T) {
	sid, err := NewDomainSID()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sid, "S-1-5-21-") || strings.Count(sid, "-") != 6 {
		t.Fatalf("bad SID %s", sid)
	}
	if UserRID(10000) != 21000 || GroupRID(10100) != 21201 {
		t.Fatal("rid algorithm changed")
	}
}

func TestValidName(t *testing.T) {
	for _, ok := range []string{"alice", "bob_2", "nas-users", "a.b"} {
		if !ValidName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "Alice", "1abc", "a b", "root;", strings.Repeat("a", 40)} {
		if ValidName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestSplitName(t *testing.T) {
	cn, sn, given := splitName("Alice Marie Example", "alice")
	if cn != "Alice Marie Example" || sn != "Example" || given != "Alice Marie" {
		t.Fatalf("got %q %q %q", cn, sn, given)
	}
	cn, sn, given = splitName("", "alice")
	if cn != "alice" || sn != "alice" || given != "" {
		t.Fatalf("got %q %q %q", cn, sn, given)
	}
}
