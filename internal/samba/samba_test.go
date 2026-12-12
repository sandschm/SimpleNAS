package samba

import (
	"strings"
	"testing"

	"simplenas/internal/config"
)

func TestRender(t *testing.T) {
	cfg := config.Default()
	cfg.Samba.NetbiosName = "NAS"
	out := Render(cfg, []Share{
		{Name: "Media", Path: "/media/simplenas/disk/media", Browseable: true,
			ReadUsers: []string{"bob"}, WriteUsers: []string{"alice"}, ReadGroups: []string{"family"},
			Xattr: true, PosixACL: true, RecycleBin: true, TimeMachine: true, TMMaxGB: 500},
		{Name: "Stick", Path: "/media/simplenas/stick", GuestOK: true, GuestWrite: true, Xattr: false},
	})
	for _, want := range []string{
		"netbios name = NAS",
		"passdb backend = ldapsam:ldaps://127.0.0.1",
		"[homes]",
		"[Media]",
		"valid users = bob alice +family",
		"write list = alice",
		"read only = yes",
		"vfs objects = catia fruit streams_xattr recycle",
		"fruit:time machine max size = 500G",
		"[Stick]",
		"valid users = nobody",
		"write list = nobody",
		"ea support = no",
		"vfs objects = \n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	// Stick section must have read only = no (guest write)
	stick := out[strings.Index(out, "[Stick]"):]
	if !strings.Contains(stick, "read only = no") {
		t.Errorf("guest-writable share must not be read only:\n%s", stick)
	}
}
