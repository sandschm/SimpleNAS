package users

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"simplenas/internal/ldap"
	"simplenas/internal/sysutil"
)

// LocalAccount is a regular login account of this host (/etc/passwd) that can
// be taken over into the directory.
type LocalAccount struct {
	Name       string
	UID, GID   int
	Gecos      string
	Home       string
	Shell      string
	Hash       string   // password hash from /etc/shadow; "" when none or locked
	Groups     []string // local supplementary groups (sudo, docker, ...)
	PasswdLine string
	ShadowLine string
}

// MigrationOutcome reports what happened to one local account.
type MigrationOutcome struct {
	Name   string
	UID    int
	Status string
	Err    error
}

const (
	passwdFile = "/etc/passwd"
	shadowFile = "/etc/shadow"
	groupFile  = "/etc/group"
	loginDefs  = "/etc/login.defs"
)

// LocalCandidates lists the regular local accounts: UID_MIN..UID_MAX from
// login.defs (1000..60000 by default), which leaves root, system accounts and
// nobody alone.
func LocalCandidates() ([]LocalAccount, error) {
	return localCandidates(passwdFile, shadowFile, groupFile, loginDefs)
}

func localCandidates(passwd, shadow, group, defs string) ([]LocalAccount, error) {
	uidMin, uidMax := uidRange(defs)
	hashes := map[string]string{}
	for _, f := range readColonFile(shadow) {
		if len(f) >= 2 {
			hashes[f[0]] = f[1]
		}
	}
	groups := map[string][]string{}
	for _, f := range readColonFile(group) {
		if len(f) >= 4 && f[3] != "" {
			for _, m := range strings.Split(f[3], ",") {
				groups[m] = append(groups[m], f[0])
			}
		}
	}
	var out []LocalAccount
	for _, f := range readColonFile(passwd) {
		if len(f) < 7 {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil || uid < uidMin || uid > uidMax || f[0] == "nobody" {
			continue
		}
		acc := LocalAccount{
			Name: f[0], UID: uid, GID: gid, Gecos: strings.SplitN(f[4], ",", 2)[0], Home: f[5], Shell: f[6],
			Groups:     groups[f[0]],
			PasswdLine: strings.Join(f, ":"),
		}
		if h, ok := hashes[f[0]]; ok {
			if strings.HasPrefix(h, "$") {
				acc.Hash = h
			}
			acc.ShadowLine = shadowLine(shadow, f[0])
		}
		out = append(out, acc)
	}
	return out, nil
}

// localGroupByGID returns the name of the local group with that gid, or "".
func localGroupByGID(gid int) string {
	for _, f := range readColonFile(groupFile) {
		if len(f) >= 3 && f[2] == strconv.Itoa(gid) {
			return f[0]
		}
	}
	return ""
}

func readColonFile(path string) [][]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var rows [][]string
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rows = append(rows, strings.Split(line, ":"))
	}
	return rows
}

func shadowLine(path, name string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, name+":") {
			return line
		}
	}
	return ""
}

func uidRange(defs string) (int, int) {
	lo, hi := 1000, 60000
	for _, f := range readColonFile(defs) {
		fields := strings.Fields(f[0])
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.Atoi(fields[1])
		if err != nil {
			continue
		}
		switch fields[0] {
		case "UID_MIN":
			lo = v
		case "UID_MAX":
			hi = v
		}
	}
	return lo, hi
}

func (a LocalAccount) inGroup(names ...string) bool {
	for _, g := range a.Groups {
		for _, n := range names {
			if g == n {
				return true
			}
		}
	}
	return false
}

// Describe is the one-line summary shown before a migration.
func (a LocalAccount) Describe() string {
	extra := []string{}
	if a.inGroup("sudo", "wheel") {
		extra = append(extra, "sudo → admin+sudo")
	}
	if a.inGroup("docker") {
		extra = append(extra, "docker")
	}
	if a.Hash == "" {
		extra = append(extra, "no password")
	}
	s := fmt.Sprintf("%s (uid %d, home %s, shell %s, primary group → nas-users", a.Name, a.UID, a.Home, a.Shell)
	if len(extra) > 0 {
		s += ", " + strings.Join(extra, ", ")
	}
	return s + ")"
}

// MigrateLocal takes the local login accounts over into the directory: each
// account is created there with the same uid, gid, home, shell and password
// hash, its passwd/shadow lines are kept under recordDir for uninstall.sh, and
// only after SSSD resolves the directory entry is the local entry removed.
// With dryRun nothing is changed; a non-empty only restricts the run to
// those account names.
func (s *Service) MigrateLocal(ctx context.Context, dryRun bool, recordDir string, only []string) ([]MigrationOutcome, error) {
	accounts, err := LocalCandidates()
	if err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, n := range only {
		if n = strings.TrimSpace(n); n != "" {
			wanted[n] = true
		}
	}
	var out []MigrationOutcome
	for _, acc := range accounts {
		if len(wanted) > 0 && !wanted[acc.Name] {
			continue
		}
		o := MigrationOutcome{Name: acc.Name, UID: acc.UID}
		o.Status, o.Err = s.migrateOne(ctx, acc, dryRun, recordDir)
		out = append(out, o)
	}
	return out, nil
}

func (s *Service) migrateOne(ctx context.Context, acc LocalAccount, dryRun bool, recordDir string) (string, error) {
	existing, err := s.LDAP.GetUser(acc.Name)
	switch {
	case err == nil && existing.UID != acc.UID:
		return "", fmt.Errorf("a directory user %q with uid %d already exists; local account (uid %d) kept", acc.Name, existing.UID, acc.UID)
	case err == nil:
		if dryRun {
			return "already in the directory; local entry would be removed", nil
		}
	case errors.Is(err, ldap.ErrNotFound):
		if dryRun {
			return "would be taken over: " + acc.Describe(), nil
		}
		spec := ldap.ImportSpec{
			Username: acc.Name, DisplayName: acc.Gecos, UID: acc.UID,
			Home: acc.Home, Shell: acc.Shell, CryptHash: acc.Hash,
			Admin: acc.inGroup("sudo", "wheel"), Sudo: acc.inGroup("sudo", "wheel"), Docker: acc.inGroup("docker"),
		}
		if _, err := s.LDAP.ImportUser(spec); err != nil {
			return "", fmt.Errorf("create directory entry: %w", err)
		}
	default:
		return "", err
	}
	if err := recordLocalLines(recordDir, acc); err != nil {
		return "", fmt.Errorf("record local entry: %w", err)
	}
	if err := resolvableViaSSS(ctx, acc.Name, acc.UID); err != nil {
		return "", err
	}
	// The directory entry's primary group is nas-users; keep the account in its
	// old local private group so group permissions on existing files still apply.
	if g := localGroupByGID(acc.GID); g == acc.Name {
		_, _ = sysutil.Run(ctx, "gpasswd", "-a", acc.Name, g)
	}
	if err := removeLocalEntry(acc.Name); err != nil {
		return "", fmt.Errorf("remove local entry: %w", err)
	}
	flushCache()
	return "taken over (local entry removed; set a password in SimpleNAS for SMB access)", nil
}

// RecordDir is where the passwd/shadow lines of taken-over accounts are kept.
func (s *Service) RecordDir() string { return filepath.Join(s.cfg.StateDir, "local-users") }

// forgetLocalRecord drops an account from the record files.
func forgetLocalRecord(dir, name string) {
	for _, f := range []string{"passwd", "shadow"} {
		path := filepath.Join(dir, f)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var keep []string
		for _, l := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if l != "" && !strings.HasPrefix(l, name+":") {
				keep = append(keep, l)
			}
		}
		content := ""
		if len(keep) > 0 {
			content = strings.Join(keep, "\n") + "\n"
		}
		_ = sysutil.WriteFileAtomic(path, []byte(content), 0o600)
	}
}

// recordLocalLines keeps the account's passwd and shadow lines (one file each,
// one line per account, replaced on repeat) so uninstall.sh can put them back.
func recordLocalLines(dir string, acc LocalAccount) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, f := range []struct{ name, line string }{{"passwd", acc.PasswdLine}, {"shadow", acc.ShadowLine}} {
		if f.line == "" {
			continue
		}
		path := filepath.Join(dir, f.name)
		var keep []string
		if data, err := os.ReadFile(path); err == nil {
			for _, l := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
				if l != "" && !strings.HasPrefix(l, acc.Name+":") {
					keep = append(keep, l)
				}
			}
		}
		keep = append(keep, f.line)
		if err := sysutil.WriteFileAtomic(path, []byte(strings.Join(keep, "\n")+"\n"), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// resolvableViaSSS waits until SSSD serves the directory entry with the
// expected uid; the local entry must not go before that.
func resolvableViaSSS(ctx context.Context, name string, uid int) error {
	var last string
	for i := 0; i < 10; i++ {
		flushCache()
		out, err := sysutil.Run(ctx, "getent", "-s", "sss", "passwd", name)
		if err == nil {
			f := strings.Split(strings.TrimSpace(out), ":")
			if len(f) >= 3 && f[2] == strconv.Itoa(uid) {
				return nil
			}
			last = strings.TrimSpace(out)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1500 * time.Millisecond):
		}
	}
	if last != "" {
		return fmt.Errorf("sssd returns %q instead of uid %d; local account kept", last, uid)
	}
	return fmt.Errorf("sssd does not resolve %s yet; local account kept (run again later)", name)
}

// removeLocalEntry drops the account from /etc/passwd and /etc/shadow,
// keeping each file's mode and ownership. Group memberships stay: the name
// keeps matching them through NSS.
func removeLocalEntry(name string) error {
	for _, path := range []string{passwdFile, shadowFile} {
		if err := dropLine(path, name); err != nil {
			return err
		}
	}
	return nil
}

func dropLine(path, name string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if !strings.HasPrefix(l, name+":") {
			keep = append(keep, l)
		}
	}
	if err := sysutil.WriteFileAtomic(path, []byte(strings.Join(keep, "\n")+"\n"), st.Mode().Perm()); err != nil {
		return err
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(path, int(sys.Uid), int(sys.Gid))
	}
	return nil
}
