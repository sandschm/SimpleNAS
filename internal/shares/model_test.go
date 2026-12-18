package shares

import "testing"

func TestValidName(t *testing.T) {
	for _, ok := range []string{"Media", "my share", "Backup-2024", "a_b.c"} {
		if !ValidName(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "global", "homes", " lead", "trail ", "x/y", "a%b", "name.", "[x]"} {
		if ValidName(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestPathAllowed(t *testing.T) {
	for _, ok := range []string{"/srv/data", "/media/simplenas/x", "/home/shared", "/mnt/usb", "/data/photos", "/opt/media", "/opt/simplenas-data"} {
		if !PathAllowed(ok, "/srv/homes", "/media/simplenas") {
			t.Errorf("%q should be allowed", ok)
		}
	}
	for _, bad := range []string{"/", "/etc", "/etc/samba", "/usr/share", "/var/lib/simplenas", "relative", "/root", "/var", "/home", "/srv", "/data",
		"/srv/homes", "/media/simplenas", "/srv/x\ny", "/srv/%U", "/opt", "/opt/simplenas", "/opt/simplenas/bin", "/opt/simplenas/plugins/example"} {
		if PathAllowed(bad, "/srv/homes", "/media/simplenas") {
			t.Errorf("%q should be forbidden", bad)
		}
	}
}

func TestAccess(t *testing.T) {
	sh := Share{ACL: []ACLEntry{{Subject: "user:alice", Access: ReadWrite}, {Subject: "group:family", Access: ReadOnly}}}
	r, w := sh.Access("alice", nil)
	if !r || !w {
		t.Fatal("alice should have rw")
	}
	r, w = sh.Access("bob", []string{"family"})
	if !r || w {
		t.Fatal("bob should have ro")
	}
	r, w = sh.Access("eve", []string{"other"})
	if r || w {
		t.Fatal("eve should have nothing")
	}
	sh.GuestOK = true
	sh.GuestAccess = ReadOnly
	r, w = sh.Access("eve", nil)
	if !r || w {
		t.Fatal("guest read expected")
	}
	if !ValidHost("192.168.1.0/24") || !ValidHost("*") || !ValidHost("pc.lan") || ValidHost("bad host") {
		t.Fatal("host validation wrong")
	}
}
