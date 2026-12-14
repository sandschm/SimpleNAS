package shares

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"simplenas/internal/config"
	"simplenas/internal/ldap"
	"simplenas/internal/nfs"
	"simplenas/internal/samba"
	"simplenas/internal/state"
	"simplenas/internal/storage"
	"simplenas/internal/system"
	"simplenas/internal/sysutil"
	"simplenas/pkg/pluginapi"
)

const docName = "shares"

// Service manages shares and applies them to the system.
type Service struct {
	cfg      *config.Config
	store    *state.Store
	ldap     *ldap.Client
	mounts   *storage.Manager
	usersGID func() int

	OnApply func(err error) // optional hook for logging
	// OnChange is called after a share was created, updated or deleted
	// (action: created|updated|deleted); used to notify plugins.
	OnChange func(action string, sh *Share)
	// Plugins validates per-plugin share options and contributes smb.conf
	// fragments; nil means no plugin support.
	Plugins PluginHook
}

// PluginHook is implemented by the plugin manager.
type PluginHook interface {
	ValidateShareOptions(opts map[string]map[string]any) (map[string]map[string]any, error)
	ShareFragments(ctx context.Context, share pluginapi.ShareInfo, opts map[string]map[string]any) []string
}

// Info converts a share to the representation plugins see.
func Info(sh *Share) pluginapi.ShareInfo {
	return pluginapi.ShareInfo{
		ID: sh.ID, Name: sh.Name, Path: sh.Path, Comment: sh.Comment, Enabled: sh.Enabled,
		SMB: sh.SMB, NFS: sh.NFS, MountID: sh.MountID, GuestOK: sh.GuestOK, RecycleBin: sh.RecycleBin,
	}
}

func (s *Service) changed(action string, sh *Share) {
	if s.OnChange != nil {
		s.OnChange(action, sh)
	}
}

// validatePluginOptions coerces the plugin options of a spec.
func (s *Service) validatePluginOptions(spec *Spec) error {
	if spec.Plugins == nil {
		return nil
	}
	for id := range spec.Plugins {
		if !pluginapi.ValidID(id) {
			return fmt.Errorf("%w: bad plugin id %q", ErrBadOption, id)
		}
	}
	if s.Plugins == nil {
		return nil
	}
	opts, err := s.Plugins.ValidateShareOptions(spec.Plugins)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBadOption, err)
	}
	if opts == nil {
		opts = map[string]map[string]any{}
	}
	spec.Plugins = opts
	return nil
}

func (s *Service) fragments(ctx context.Context, sh *Share) []string {
	if s.Plugins == nil {
		return nil
	}
	return s.Plugins.ShareFragments(ctx, Info(sh), sh.Plugins)
}

// New creates a service.
func New(cfg *config.Config, st *state.Store, l *ldap.Client, mounts *storage.Manager, gidFn func() int) *Service {
	if gidFn == nil {
		gidFn = func() int { return 10000 }
	}
	return &Service{cfg: cfg, store: st, ldap: l, mounts: mounts, usersGID: gidFn}
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Service) load() ([]*Share, error) {
	var list []*Share
	if err := s.store.Load(docName, &list); err != nil {
		return nil, err
	}
	for _, sh := range list {
		sh.Normalize()
	}
	return list, nil
}

func (s *Service) save(list []*Share) error {
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	return s.store.Save(docName, list)
}

func (s *Service) enrich(sh *Share) {
	st, err := os.Stat(sh.Path)
	sh.Exists = err == nil && st.IsDir()
	if mi, ok := storage.MountOf(sh.Path); ok {
		sh.FSType = storage.NormalizeFSType(mi.FSType)
		sh.PosixACL = storage.SupportsPosixACL(mi.FSType)
	}
	if sh.Exists {
		if total, used, err := system.DiskUsage(sh.Path); err == nil {
			sh.Total, sh.Used = total, used
		}
	}
}

// List returns all shares.
func (s *Service) List() ([]*Share, error) {
	unlock := s.store.Lock(docName)
	list, err := s.load()
	unlock()
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []*Share{}
	}
	for _, sh := range list {
		s.enrich(sh)
	}
	return list, nil
}

// Get returns one share.
func (s *Service) Get(id string) (*Share, error) {
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	for _, sh := range list {
		if sh.ID == id {
			return sh, nil
		}
	}
	return nil, ErrNotFound
}

// validate checks a spec against directory contents and other shares.
func (s *Service) validate(spec *Spec, list []*Share, selfID string) error {
	spec.Name = strings.TrimSpace(spec.Name)
	if !ValidName(spec.Name) {
		return ErrInvalidName
	}
	for _, other := range list {
		if other.ID != selfID && strings.EqualFold(other.Name, spec.Name) {
			return ErrNameTaken
		}
	}
	spec.Path = filepath.Clean(strings.TrimSpace(spec.Path))
	if !filepath.IsAbs(spec.Path) || !PathAllowed(spec.Path, s.cfg.LDAP.HomeBase, s.cfg.Storage.MountBase) {
		return ErrBadPath
	}
	spec.Comment = cleanText(spec.Comment)
	if err := s.validatePluginOptions(spec); err != nil {
		return err
	}
	if len(spec.ACL) > 0 && s.ldap != nil {
		users, err := s.ldap.ListUsers()
		if err != nil {
			return err
		}
		groups, err := s.ldap.ListGroups()
		if err != nil {
			return err
		}
		known := map[string]bool{}
		for _, u := range users {
			known["user:"+u.Username] = true
		}
		for _, g := range groups {
			known["group:"+g.Name] = true
		}
		seen := map[string]bool{}
		clean := spec.ACL[:0]
		for _, e := range spec.ACL {
			if seen[e.Subject] {
				continue
			}
			if !known[e.Subject] {
				return fmt.Errorf("%w: %s", ErrBadSubject, e.Subject)
			}
			seen[e.Subject] = true
			clean = append(clean, e)
		}
		spec.ACL = clean
	}
	for i, c := range spec.NFSClients {
		c.Host = strings.TrimSpace(c.Host)
		if c.Host == "" {
			c.Host = "*"
		}
		if !ValidHost(c.Host) {
			return fmt.Errorf("invalid NFS client %q", c.Host)
		}
		spec.NFSClients[i] = c
	}
	if spec.NFS && len(spec.NFSClients) == 0 {
		host := s.cfg.NFS.DefaultClients
		if host == "" {
			host = system.PrimarySubnet()
		}
		if host == "" {
			host = "*"
		}
		spec.NFSClients = []NFSClient{{Host: host, Access: ReadWrite}}
	}
	if spec.GuestAccess == "" {
		spec.GuestAccess = ReadOnly
	}
	return nil
}

func boolOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

// Create adds a share and applies the configuration.
func (s *Service) Create(ctx context.Context, spec Spec) (*Share, error) {
	unlock := s.store.Lock(docName)
	defer unlock()
	list, err := s.load()
	if err != nil {
		return nil, err
	}
	if err := s.validate(&spec, list, ""); err != nil {
		return nil, err
	}
	if st, err := os.Stat(spec.Path); err != nil {
		if !spec.CreateDir {
			return nil, fmt.Errorf("directory %s does not exist", spec.Path)
		}
		if err := createShareDir(spec.Path); err != nil {
			return nil, err
		}
	} else if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", spec.Path)
	}
	now := time.Now()
	sh := &Share{
		ID: newID(), Name: spec.Name, Path: spec.Path, Comment: strings.TrimSpace(spec.Comment),
		Enabled: boolOr(spec.Enabled, true), Browseable: boolOr(spec.Browseable, true),
		GuestOK: spec.GuestOK, GuestAccess: spec.GuestAccess, ACL: spec.ACL,
		SMB: boolOr(spec.SMB, true), NFS: spec.NFS, NFSClients: spec.NFSClients,
		TimeMachine: spec.TimeMachine, TMMaxGB: spec.TMMaxGB, RecycleBin: spec.RecycleBin,
		MountID: spec.MountID, Plugins: compactOptions(spec.Plugins), Created: now, Updated: now,
	}
	sh.Normalize()
	list = append(list, sh)
	if err := s.save(list); err != nil {
		return nil, err
	}
	err = joinErr(s.applyPermissions(ctx, sh, spec.ApplyACL), s.apply(ctx, list))
	s.enrich(sh)
	s.changed("created", sh)
	return sh, err
}

// compactOptions drops empty plugin maps so the document stays small.
func compactOptions(in map[string]map[string]any) map[string]map[string]any {
	var out map[string]map[string]any
	for id, vals := range in {
		if len(vals) == 0 {
			continue
		}
		if out == nil {
			out = map[string]map[string]any{}
		}
		out[id] = vals
	}
	return out
}

// Update modifies a share.
func (s *Service) Update(ctx context.Context, id string, spec Spec) (*Share, error) {
	unlock := s.store.Lock(docName)
	defer unlock()
	list, err := s.load()
	if err != nil {
		return nil, err
	}
	var sh *Share
	for _, x := range list {
		if x.ID == id {
			sh = x
		}
	}
	if sh == nil {
		return nil, ErrNotFound
	}
	if err := s.validate(&spec, list, id); err != nil {
		return nil, err
	}
	if st, err := os.Stat(spec.Path); err != nil {
		if !spec.CreateDir {
			return nil, fmt.Errorf("directory %s does not exist", spec.Path)
		}
		if err := createShareDir(spec.Path); err != nil {
			return nil, err
		}
	} else if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", spec.Path)
	}
	sh.Name, sh.Path, sh.Comment = spec.Name, spec.Path, strings.TrimSpace(spec.Comment)
	sh.Enabled = boolOr(spec.Enabled, sh.Enabled)
	sh.Browseable = boolOr(spec.Browseable, sh.Browseable)
	sh.GuestOK, sh.GuestAccess, sh.ACL = spec.GuestOK, spec.GuestAccess, spec.ACL
	sh.SMB = boolOr(spec.SMB, sh.SMB)
	sh.NFS, sh.NFSClients = spec.NFS, spec.NFSClients
	sh.TimeMachine, sh.TMMaxGB, sh.RecycleBin = spec.TimeMachine, spec.TMMaxGB, spec.RecycleBin
	sh.MountID = spec.MountID
	if spec.Plugins != nil {
		sh.Plugins = compactOptions(spec.Plugins)
	}
	sh.Updated = time.Now()
	sh.Normalize()
	if err := s.save(list); err != nil {
		return nil, err
	}
	err = joinErr(s.applyPermissions(ctx, sh, spec.ApplyACL), s.apply(ctx, list))
	s.enrich(sh)
	s.changed("updated", sh)
	return sh, err
}

func joinErr(errs ...error) error {
	var msgs []string
	for _, e := range errs {
		if e != nil {
			msgs = append(msgs, e.Error())
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	return errors.New(strings.Join(msgs, "; "))
}

// Delete removes a share definition. Data is never deleted.
func (s *Service) Delete(ctx context.Context, id string) error {
	unlock := s.store.Lock(docName)
	defer unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	idx := -1
	for i, x := range list {
		if x.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		return ErrNotFound
	}
	removed := list[idx]
	list = append(list[:idx], list[idx+1:]...)
	if err := s.save(list); err != nil {
		return err
	}
	err = s.apply(ctx, list)
	s.changed("deleted", removed)
	return err
}

// DeleteByMount removes all shares that reference a mount (or live under
// its mount point) and returns their names.
func (s *Service) DeleteByMount(ctx context.Context, mountID, mountPoint string) ([]string, error) {
	unlock := s.store.Lock(docName)
	defer unlock()
	list, err := s.load()
	if err != nil {
		return nil, err
	}
	var keep []*Share
	var removed []string
	for _, sh := range list {
		under := mountPoint != "" && (sh.Path == mountPoint || strings.HasPrefix(sh.Path, strings.TrimSuffix(mountPoint, "/")+"/"))
		if (mountID != "" && sh.MountID == mountID) || under {
			removed = append(removed, sh.Name)
			continue
		}
		keep = append(keep, sh)
	}
	if len(removed) == 0 {
		return []string{}, nil
	}
	if err := s.save(keep); err != nil {
		return nil, err
	}
	return removed, s.apply(ctx, keep)
}

// SharesUnder returns shares located on a mount point.
func (s *Service) SharesUnder(mountID, mountPoint string) ([]*Share, error) {
	list, err := s.List()
	if err != nil {
		return nil, err
	}
	var out []*Share
	for _, sh := range list {
		under := mountPoint != "" && (sh.Path == mountPoint || strings.HasPrefix(sh.Path, strings.TrimSuffix(mountPoint, "/")+"/"))
		if (mountID != "" && sh.MountID == mountID) || under {
			out = append(out, sh)
		}
	}
	return out, nil
}

// Apply re-renders Samba and NFS configuration from the stored shares.
func (s *Service) Apply(ctx context.Context) error {
	unlock := s.store.Lock(docName)
	defer unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	return s.apply(ctx, list)
}

func (s *Service) apply(ctx context.Context, list []*Share) error {
	var errs []string
	smbShares := make([]samba.Share, 0, len(list))
	nfsExports := make([]nfs.Export, 0)
	for _, sh := range list {
		if !sh.Enabled {
			continue
		}
		fstype := ""
		if mi, ok := storage.MountOf(sh.Path); ok {
			fstype = mi.FSType
		}
		if sh.SMB {
			roU, rwU, roG, rwG := sh.Subjects()
			smbShares = append(smbShares, samba.Share{
				Name: sh.Name, Path: sh.Path, Comment: sh.Comment, Browseable: sh.Browseable,
				GuestOK: sh.GuestOK, GuestWrite: sh.GuestAccess == ReadWrite,
				ReadUsers: roU, WriteUsers: rwU, ReadGroups: roG, WriteGroups: rwG,
				TimeMachine: sh.TimeMachine, TMMaxGB: sh.TMMaxGB, RecycleBin: sh.RecycleBin,
				Xattr: storage.SupportsXattr(fstype), PosixACL: storage.SupportsPosixACL(fstype),
				Extra: s.fragments(ctx, sh),
			})
		}
		if sh.NFS {
			ex := nfs.Export{Path: sh.Path}
			for _, c := range sh.NFSClients {
				ex.Clients = append(ex.Clients, nfs.Client{Host: c.Host, ReadWrite: c.Access == ReadWrite})
			}
			nfsExports = append(nfsExports, ex)
		}
	}
	if err := samba.Apply(ctx, s.cfg, smbShares); err != nil {
		errs = append(errs, "samba: "+err.Error())
	}
	if err := nfs.Apply(ctx, s.cfg, nfsExports); err != nil {
		errs = append(errs, "nfs: "+err.Error())
	}
	var err error
	if len(errs) > 0 {
		err = errors.New(strings.Join(errs, "; "))
	}
	if s.OnApply != nil {
		s.OnApply(err)
	}
	return err
}

// createShareDir creates the share root. Parents that do not exist yet are
// created world-traversable (0755); without the execute bit on every path
// component no user could reach the share, however good its own ACL is. The
// share directory itself gets its final mode and ACL from applyPermissions.
func createShareDir(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0o770|os.ModeSetgid); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// applyPermissions sets ownership, mode and POSIX ACLs on the share root.
// Only named ACL entries grant access: the owning group carries no rights,
// so users that are not listed get nothing even via NFS or local login.
func (s *Service) applyPermissions(ctx context.Context, sh *Share, recursive bool) error {
	mi, ok := storage.MountOf(sh.Path)
	if !ok || !storage.SupportsPosixACL(mi.FSType) {
		return nil
	}
	if _, err := sysutil.Run(ctx, "chown", "root:root", sh.Path); err != nil {
		return err
	}
	if err := os.Chmod(sh.Path, 0o770|os.ModeSetgid); err != nil {
		return err
	}
	if !sysutil.CommandExists("setfacl") {
		return errors.New("setfacl is not installed (package acl)")
	}
	var access, defaults []string
	add := func(kind, name, perm string) {
		access = append(access, fmt.Sprintf("%s:%s:%s", kind, name, perm))
		defaults = append(defaults, fmt.Sprintf("d:%s:%s:%s", kind, name, perm))
	}
	add("u", "", "rwx")
	add("g", "", "---")
	add("o", "", "---")
	for _, e := range sh.ACL {
		kind, name := e.Kind()
		perm := "r-X"
		if e.Access == ReadWrite {
			perm = "rwX"
		}
		switch kind {
		case "user":
			add("u", name, perm)
		case "group":
			add("g", name, perm)
		}
	}
	if sh.GuestOK {
		perm := "r-X"
		if sh.GuestAccess == ReadWrite {
			perm = "rwX"
		}
		add("u", "nobody", perm)
	}
	add("m", "", "rwx")
	spec := strings.Join(append(access, defaults...), ",")
	// Replace the ACL of the share root atomically.
	if _, err := sysutil.Run(ctx, "setfacl", "--set", spec, sh.Path); err != nil {
		return fmt.Errorf("set permissions: %w", err)
	}
	if recursive {
		ctx2, cancel := context.WithTimeout(ctx, 2*time.Hour)
		defer cancel()
		if _, err := sysutil.Run(ctx2, "setfacl", "-R", "-b", sh.Path); err != nil {
			return fmt.Errorf("reset permissions recursively: %w", err)
		}
		if _, err := sysutil.Run(ctx2, "setfacl", "-R", "-m", spec, sh.Path); err != nil {
			return fmt.Errorf("apply permissions recursively: %w", err)
		}
	}
	return nil
}

// RemoveSubject deletes ACL entries of a deleted user or group from all
// shares and re-applies the configuration.
func (s *Service) RemoveSubject(ctx context.Context, subject string) error {
	unlock := s.store.Lock(docName)
	defer unlock()
	list, err := s.load()
	if err != nil {
		return err
	}
	changed := false
	for _, sh := range list {
		kept := sh.ACL[:0]
		for _, e := range sh.ACL {
			if e.Subject == subject {
				changed = true
				continue
			}
			kept = append(kept, e)
		}
		sh.ACL = kept
	}
	if !changed {
		return nil
	}
	if err := s.save(list); err != nil {
		return err
	}
	for _, sh := range list {
		_ = s.applyPermissions(ctx, sh, false)
	}
	return s.apply(ctx, list)
}

func cleanText(t string) string {
	t = strings.TrimSpace(t)
	var b strings.Builder
	for _, r := range t {
		if r < 0x20 || r == 0x7f || r == '%' {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// ConnectInfo lists how clients reach a share.
type ConnectInfo struct {
	SMBURL    string   `json:"smb_url"`
	UNCPath   string   `json:"unc_path"`
	NFSPath   string   `json:"nfs_path,omitempty"`
	Hostnames []string `json:"hostnames"`
}

// Connect returns connection strings for a share.
func (s *Service) Connect(sh *Share) ConnectInfo {
	host, _ := os.Hostname()
	host = strings.Split(host, ".")[0]
	ips := system.IPv4Addresses()
	primary := host + ".local"
	if len(ips) > 0 {
		primary = ips[0]
	}
	ci := ConnectInfo{
		SMBURL:    fmt.Sprintf("smb://%s/%s", primary, sh.Name),
		UNCPath:   fmt.Sprintf(`\\%s\%s`, primary, sh.Name),
		Hostnames: append([]string{host + ".local"}, ips...),
	}
	if sh.NFS {
		ci.NFSPath = fmt.Sprintf("%s:%s", primary, sh.Path)
	}
	return ci
}
