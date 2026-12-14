// Package samba renders smb.conf and reloads the Samba daemons.
package samba

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"simplenas/internal/config"
	"simplenas/internal/sysutil"
)

// Share is what the renderer needs to know about one share.
type Share struct {
	Name        string
	Path        string
	Comment     string
	Browseable  bool
	GuestOK     bool
	GuestWrite  bool
	ReadUsers   []string
	WriteUsers  []string
	ReadGroups  []string
	WriteGroups []string
	TimeMachine bool
	TMMaxGB     int
	RecycleBin  bool
	Xattr       bool // filesystem supports extended attributes
	PosixACL    bool
	// Extra holds sanitized "key = value" lines contributed by plugins (and
	// "# comment" markers). "vfs objects" entries are merged into the
	// module list ahead of the core modules; other lines are appended.
	Extra []string
}

// Render produces the complete smb.conf.
func Render(cfg *config.Config, shares []Share) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("# Managed by SimpleNAS. Manual edits are overwritten.")
	w("# Global extras: see samba.extra_global in /etc/simplenas/config.yaml")
	w("[global]")
	w("   workgroup = %s", cfg.Samba.Workgroup)
	w("   netbios name = %s", cfg.Samba.NetbiosName)
	w("   server string = %s", cfg.Samba.ServerString)
	w("   server role = standalone server")
	w("   security = user")
	w("   passdb backend = ldapsam:%s", cfg.LDAP.URI)
	w("   ldap admin dn = %s", cfg.LDAP.AdminDN)
	w("   ldap suffix = %s", cfg.LDAP.BaseDN)
	w("   ldap user suffix = %s", cfg.LDAP.UsersOU)
	w("   ldap group suffix = %s", cfg.LDAP.GroupsOU)
	w("   ldap ssl = off")
	w("   ldap passwd sync = yes")
	w("   ldapsam:trusted = yes")
	w("   ldap timeout = 15")
	w("   obey pam restrictions = no")
	w("   unix password sync = no")
	w("   pam password change = no")
	w("   map to guest = Bad User")
	w("   guest account = nobody")
	w("   usershare max shares = 0")
	w("   server min protocol = SMB2_02")
	w("   logging = systemd")
	w("   log level = 1")
	w("   disable spoolss = yes")
	w("   load printers = no")
	w("   printing = bsd")
	w("   printcap name = /dev/null")
	w("   dns proxy = no")
	w("   multicast dns register = yes")
	w("   ea support = yes")
	w("   store dos attributes = yes")
	// DOS attributes live in the user.DOSATTRIB xattr; never map them onto
	// Unix permission bits (the archive bit would turn every new file 0744).
	w("   map archive = no")
	w("   map hidden = no")
	w("   map system = no")
	w("   map readonly = no")
	w("   map acl inherit = yes")
	// With "inherit acls = yes" Samba creates files mode 0777 so that default
	// ACLs apply unmasked, which turns every new file executable. The kernel
	// propagates default ACLs anyway; create/directory mask set the mask.
	w("   inherit acls = no")
	w("   vfs objects = catia fruit streams_xattr")
	w("   fruit:metadata = stream")
	w("   fruit:model = MacSamba")
	w("   fruit:posix_rename = yes")
	w("   fruit:veto_appledouble = no")
	w("   fruit:nfs_aces = no")
	w("   fruit:wipe_intentionally_left_blank_rfork = yes")
	w("   fruit:delete_empty_adfiles = yes")
	w("   fruit:zero_file_id = yes")
	w("   hide files = /.recycle/lost+found/")
	if cfg.Samba.HomesShare {
		w("")
		w("[homes]")
		w("   comment = Home directory")
		w("   browseable = no")
		w("   read only = no")
		w("   valid users = %%S")
		w("   create mask = 0600")
		w("   directory mask = 0700")
	}
	sorted := append([]Share(nil), shares...)
	sort.Slice(sorted, func(i, j int) bool { return strings.ToLower(sorted[i].Name) < strings.ToLower(sorted[j].Name) })
	for _, s := range sorted {
		w("")
		w("[%s]", sanitize(s.Name))
		if s.Comment != "" {
			w("   comment = %s", sanitize(s.Comment))
		}
		w("   path = %s", sanitize(s.Path))
		w("   browseable = %s", yesno(s.Browseable))
		w("   read only = %s", yesno(!(s.GuestOK && s.GuestWrite)))
		w("   guest ok = %s", yesno(s.GuestOK))
		valid := append(users(s.ReadUsers), users(s.WriteUsers)...)
		valid = append(valid, groups(s.ReadGroups)...)
		valid = append(valid, groups(s.WriteGroups)...)
		if s.GuestOK {
			valid = append(valid, "nobody")
		}
		if len(valid) > 0 {
			w("   valid users = %s", strings.Join(valid, " "))
		} else {
			w("   valid users = nobody-nobody-nobody") // nobody matches: share is locked
		}
		writers := append(users(s.WriteUsers), groups(s.WriteGroups)...)
		if s.GuestOK && s.GuestWrite {
			writers = append(writers, "nobody")
		}
		if len(writers) > 0 {
			w("   write list = %s", strings.Join(writers, " "))
		}
		if s.PosixACL {
			w("   create mask = 0660")
			w("   directory mask = 2770")
		} else {
			w("   create mask = 0660")
			w("   directory mask = 0770")
		}
		vfs := []string{}
		if s.Xattr {
			vfs = append(vfs, "catia", "fruit", "streams_xattr")
		} else {
			w("   ea support = no")
			w("   store dos attributes = no")
		}
		if s.RecycleBin {
			vfs = append(vfs, "recycle")
		}
		extraVFS, extraLines := splitExtra(s.Extra)
		vfs = mergeModules(extraVFS, vfs)
		w("   vfs objects = %s", strings.Join(vfs, " "))
		if s.RecycleBin {
			w("   recycle:repository = .recycle/%%U")
			w("   recycle:keeptree = yes")
			w("   recycle:versions = yes")
			w("   recycle:touch = yes")
			w("   recycle:directory_mode = 0770")
			w("   recycle:exclude = *.tmp,*.temp,~$*,*.part")
		}
		if s.TimeMachine && s.Xattr {
			w("   fruit:time machine = yes")
			if s.TMMaxGB > 0 {
				w("   fruit:time machine max size = %dG", s.TMMaxGB)
			}
		}
		for _, l := range extraLines {
			w("   %s", l)
		}
	}
	return b.String()
}

// splitExtra separates "vfs objects = a b" lines (returned as module names)
// from the other extra lines.
func splitExtra(extra []string) (modules []string, lines []string) {
	for _, l := range extra {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if k, v, ok := strings.Cut(t, "="); ok && strings.Join(strings.Fields(strings.ToLower(k)), " ") == "vfs objects" {
			modules = append(modules, strings.Fields(v)...)
			continue
		}
		lines = append(lines, t)
	}
	return modules, lines
}

// mergeModules puts plugin modules first (they must see the request before
// fruit/streams_xattr/recycle rewrite it) and drops duplicates.
func mergeModules(first, then []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range append(append([]string{}, first...), then...) {
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

func yesno(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

func users(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, n)
	}
	return out
}

func groups(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, "+"+n)
	}
	return out
}

// sanitize strips characters that would change the meaning of smb.conf
// (newlines start new options, % starts a macro).
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f || r == '%':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// Apply writes smb.conf (validated with testparm) and reloads smbd.
func Apply(ctx context.Context, cfg *config.Config, shares []Share) error {
	content := Render(cfg, shares)
	path := cfg.Samba.ConfFile
	if path == "" {
		path = "/etc/samba/smb.conf"
	}
	if sysutil.CommandExists("testparm") {
		tmp := filepath.Join(os.TempDir(), "simplenas-smb.conf")
		if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
			return err
		}
		defer os.Remove(tmp)
		if _, err := sysutil.Run(ctx, "testparm", "-s", "--suppress-prompt", tmp); err != nil {
			return fmt.Errorf("generated smb.conf is invalid: %w", err)
		}
	}
	changed, err := sysutil.WriteFileIfChanged(path, []byte(content), 0o644)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	return Reload(ctx)
}

// Reload asks all Samba daemons to re-read the configuration.
func Reload(ctx context.Context) error {
	if sysutil.CommandExists("smbcontrol") {
		if _, err := sysutil.Run(ctx, "smbcontrol", "all", "reload-config"); err == nil {
			return nil
		}
	}
	if sysutil.UnitExists(ctx, "smbd.service") {
		return sysutil.Systemctl(ctx, "reload-or-restart", "smbd")
	}
	return nil
}

// Restart restarts smbd and nmbd (needed after global changes).
func Restart(ctx context.Context) error {
	var firstErr error
	for _, u := range []string{"smbd", "nmbd"} {
		if sysutil.UnitExists(ctx, u+".service") {
			if err := sysutil.Systemctl(ctx, "restart", u); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Status reports whether smbd is running and the number of sessions.
type Status struct {
	Running  bool `json:"running"`
	Sessions int  `json:"sessions"`
}

// GetStatus inspects smbd.
func GetStatus(ctx context.Context) Status {
	active, _ := sysutil.UnitState(ctx, "smbd.service")
	st := Status{Running: active == "active"}
	if st.Running && sysutil.CommandExists("smbstatus") {
		if out, err := sysutil.Run(ctx, "smbstatus", "-b"); err == nil {
			for _, line := range strings.Split(out, "\n") {
				f := strings.Fields(line)
				if len(f) >= 4 && isPID(f[0]) {
					st.Sessions++
				}
			}
		}
	}
	return st
}

func isPID(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
