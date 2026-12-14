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
		"passdb backend = ldapsam:ldaps://localhost",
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

func TestRenderExtraFragments(t *testing.T) {
	cfg := config.Default()
	out := Render(cfg, []Share{{
		Name: "media", Path: "/srv/media", Xattr: true, RecycleBin: true,
		Extra: []string{"# plugin clamav", "vfs objects = virusfilter", "virusfilter:scanner = clamav", "vfs objects = fruit extra_mod", "", "VFS Objects = virusfilter"},
	}})
	want := "   vfs objects = virusfilter fruit extra_mod catia streams_xattr recycle\n"
	if !strings.Contains(out, want) {
		t.Fatalf("vfs merge missing %q in:\n%s", want, out)
	}
	section := out[strings.Index(out, "[media]"):]
	if strings.Count(section, "vfs objects =") != 1 {
		t.Fatalf("vfs objects must appear once in the share section:\n%s", section)
	}
	if !strings.Contains(out, "   # plugin clamav\n") || !strings.Contains(out, "   virusfilter:scanner = clamav\n") {
		t.Fatalf("extra lines missing:\n%s", out)
	}
	idx := strings.Index(out, "virusfilter:scanner")
	if idx < strings.Index(out, "recycle:exclude") {
		t.Fatal("extra lines must come after the core lines")
	}
	mods, lines := splitExtra(nil)
	if mods != nil || lines != nil {
		t.Fatal("nil extra")
	}
	if m := mergeModules([]string{"a", "b"}, []string{"b", "", "c"}); strings.Join(m, " ") != "a b c" {
		t.Fatalf("merge: %v", m)
	}
}
