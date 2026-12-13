// Package users combines directory operations with home directory handling.
package users

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"simplenas/internal/config"
	"simplenas/internal/ldap"
	"simplenas/internal/sysutil"
)

// Service manages users, groups and their home directories.
type Service struct {
	cfg  *config.Config
	LDAP *ldap.Client
}

// New returns a service.
func New(cfg *config.Config, l *ldap.Client) *Service {
	return &Service{cfg: cfg, LDAP: l}
}

// flushCache tells SSSD to forget cached entries so changes become visible
// to Samba/NSS immediately. Best effort.
func flushCache() {
	if sysutil.CommandExists("sss_cache") {
		_, _ = sysutil.Run(context.Background(), "sss_cache", "-E")
	}
}

// EnsureHome creates the user's home directory if missing (mode 0700,
// skeleton files copied, owned by the user).
func (s *Service) EnsureHome(u *ldap.User) error {
	if u.Home == "" || !filepath.IsAbs(u.Home) {
		return fmt.Errorf("user %s has no valid home directory", u.Username)
	}
	if st, err := os.Stat(u.Home); err == nil {
		if !st.IsDir() {
			return fmt.Errorf("%s exists and is not a directory", u.Home)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(u.Home), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(u.Home, 0o700); err != nil {
		return err
	}
	if skel := s.cfg.LDAP.SkelDir; skel != "" && sysutil.FileExists(skel) {
		// cp -a skel/. also copies the mode and timestamps of /etc/skel onto
		// the home directory itself, so the mode is fixed again below.
		_, _ = sysutil.Run(context.Background(), "cp", "-a", skel+"/.", u.Home+"/")
	}
	if _, err := sysutil.Run(context.Background(), "chown", "-R", fmt.Sprintf("%d:%d", u.UID, u.GID), u.Home); err != nil {
		return err
	}
	return os.Chmod(u.Home, 0o700)
}

// ErrLocalAccount is returned when a user or group name is already taken by a
// local account of the NAS itself (/etc/passwd, /etc/group). Such a directory
// entry would be shadowed by the local one and leak its groups into it.
var ErrLocalAccount = errors.New("name is taken by a local system account on this NAS; choose another name")

// localAccount reports whether name is defined in a local NSS file such as
// /etc/passwd or /etc/group. A directory account with the same name would be
// shadowed by the local one on the NAS itself while still merging its group
// memberships into every login of the local user.
func localAccount(file, name string) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if n, _, ok := strings.Cut(sc.Text(), ":"); ok && n == name {
			return true
		}
	}
	return false
}

// Create adds the user and creates the home directory.
func (s *Service) Create(spec ldap.UserSpec) (*ldap.User, error) {
	if name := strings.ToLower(strings.TrimSpace(spec.Username)); localAccount("/etc/passwd", name) {
		return nil, fmt.Errorf("%w: user %q", ErrLocalAccount, name)
	}
	u, err := s.LDAP.CreateUser(spec)
	if err != nil {
		return nil, err
	}
	flushCache()
	if err := s.EnsureHome(u); err != nil {
		return u, fmt.Errorf("user created but home directory failed: %w", err)
	}
	return u, nil
}

// Update modifies a user.
func (s *Service) Update(name string, spec ldap.UserSpec) (*ldap.User, error) {
	u, err := s.LDAP.UpdateUser(name, spec)
	if err != nil {
		return nil, err
	}
	flushCache()
	_ = s.EnsureHome(u)
	return u, nil
}

// Delete removes the user and, if requested, the home directory.
func (s *Service) Delete(name string, deleteHome bool) error {
	u, err := s.LDAP.GetUser(name)
	if err != nil {
		return err
	}
	if err := s.LDAP.DeleteUser(name); err != nil {
		return err
	}
	flushCache()
	// A deleted account must not come back as a local account on uninstall.
	forgetLocalRecord(s.RecordDir(), name)
	if deleteHome && u.Home != "" && s.isInsideHomeBase(u.Home) {
		return os.RemoveAll(u.Home)
	}
	return nil
}

func (s *Service) isInsideHomeBase(p string) bool {
	rel, err := filepath.Rel(s.cfg.LDAP.HomeBase, p)
	if err != nil {
		return false
	}
	return rel != "." && !strings.HasPrefix(rel, "..")
}

// MigrateHomes moves all home directories under the current base to a new
// base, updates the directory and saves the configuration. When move is
// false, only new users get the new location.
func (s *Service) MigrateHomes(newBase string, move bool) error {
	newBase = filepath.Clean(newBase)
	if !filepath.IsAbs(newBase) {
		return errors.New("home base must be absolute")
	}
	if newBase == "/" {
		return errors.New("home base must not be /")
	}
	if err := os.MkdirAll(newBase, 0o755); err != nil {
		return err
	}
	oldBase := s.cfg.LDAP.HomeBase
	users, err := s.LDAP.ListUsers()
	if err != nil {
		return err
	}
	var errs []string
	for _, u := range users {
		if !move {
			break
		}
		if u.Home != filepath.Join(oldBase, u.Username) {
			continue // custom location, leave alone
		}
		dst := filepath.Join(newBase, u.Username)
		if sysutil.FileExists(u.Home) && !sysutil.FileExists(dst) {
			if _, err := sysutil.Run(context.Background(), "mv", u.Home, dst); err != nil {
				errs = append(errs, fmt.Sprintf("%s: %v", u.Username, err))
				continue
			}
		}
		if err := s.LDAP.UpdateHome(u.Username, dst); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", u.Username, err))
		}
	}
	s.cfg.LDAP.HomeBase = newBase
	if err := s.cfg.Save(); err != nil {
		return err
	}
	flushCache()
	if len(errs) > 0 {
		return fmt.Errorf("some homes were not migrated: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Group helpers simply forward to LDAP and flush the cache.

func (s *Service) CreateGroup(spec ldap.GroupSpec) (*ldap.Group, error) {
	if name := strings.ToLower(strings.TrimSpace(spec.Name)); localAccount("/etc/group", name) && name != s.cfg.LDAP.DockerGroup {
		return nil, fmt.Errorf("%w: group %q", ErrLocalAccount, name)
	}
	g, err := s.LDAP.CreateGroup(spec)
	flushCache()
	return g, err
}

func (s *Service) UpdateGroup(name string, spec ldap.GroupSpec) (*ldap.Group, error) {
	g, err := s.LDAP.UpdateGroup(name, spec)
	flushCache()
	return g, err
}

func (s *Service) DeleteGroup(name string) error {
	err := s.LDAP.DeleteGroup(name)
	flushCache()
	return err
}
