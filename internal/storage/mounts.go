package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"simplenas/internal/config"
	"simplenas/internal/state"
	"simplenas/internal/system"
	"simplenas/internal/sysutil"
)

// Mount kinds.
const (
	KindDisk = "disk" // local block device, by UUID
	KindNFS  = "nfs"
	KindCIFS = "cifs"
	KindZFS  = "zfs"
)

// Mount is a SimpleNAS-managed mount.
type Mount struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	Source     string    `json:"source"`
	FSType     string    `json:"fstype"`
	Options    string    `json:"options"`
	MountPoint string    `json:"mountpoint"`
	Username   string    `json:"username,omitempty"`
	Automount  bool      `json:"automount"`
	Created    time.Time `json:"created"`

	// live fields
	Mounted bool   `json:"mounted"`
	Total   uint64 `json:"total"`
	Used    uint64 `json:"used"`
	Device  string `json:"device,omitempty"`
	Present bool   `json:"present"`
	Status  string `json:"status,omitempty"`
	ACL     bool   `json:"posix_acl"`
}

// MountRequest creates a mount.
type MountRequest struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Device   string `json:"device,omitempty"`   // disk: /dev/sdb1
	UUID     string `json:"uuid,omitempty"`     // disk: alternative to device
	Server   string `json:"server,omitempty"`   // nfs/cifs
	Path     string `json:"path,omitempty"`     // nfs export or cifs share
	Username string `json:"username,omitempty"` // cifs
	Password string `json:"password,omitempty"` // cifs
	Domain   string `json:"domain,omitempty"`   // cifs
	Options  string `json:"options,omitempty"`  // extra options
	ReadOnly bool   `json:"read_only"`
	Pool     string `json:"pool,omitempty"` // zfs
}

var (
	optionsRe = regexp.MustCompile(`^[A-Za-z0-9_=,.:/@+-]*$`)
	hostRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,253}$`)
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9 _.-]{0,64}$`)
)

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// validate rejects values that could break generated units or credential files.
func (r MountRequest) validate() error {
	if !nameRe.MatchString(r.Name) {
		return errors.New("invalid mount name")
	}
	if !optionsRe.MatchString(r.Options) {
		return errors.New("invalid mount options")
	}
	if r.Server != "" && !hostRe.MatchString(r.Server) {
		return errors.New("invalid server name")
	}
	if hasControl(r.Path) || strings.ContainsAny(r.Path, "\\ ") && r.Kind == KindNFS {
		return errors.New("invalid remote path")
	}
	if hasControl(r.Username) || hasControl(r.Domain) || hasControl(r.Password) || strings.ContainsAny(r.Username+r.Domain, "=") {
		return errors.New("invalid credentials")
	}
	if hasControl(r.Device) || hasControl(r.UUID) || hasControl(r.Pool) {
		return errors.New("invalid device")
	}
	return nil
}

// Manager persists mounts and renders systemd units.
type Manager struct {
	cfg   *config.Config
	store *state.Store
	gid   func() int // group id for fat/ntfs mounts
}

const docName = "mounts"

// NewManager returns a mount manager. gidFn resolves the users group id.
func NewManager(cfg *config.Config, st *state.Store, gidFn func() int) *Manager {
	if gidFn == nil {
		gidFn = func() int { return 10000 }
	}
	return &Manager{cfg: cfg, store: st, gid: gidFn}
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Manager) load() ([]*Mount, error) {
	var list []*Mount
	if err := m.store.Load(docName, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (m *Manager) save(list []*Mount) error {
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return m.store.Save(docName, list)
}

// List returns all mounts with live status.
func (m *Manager) List(ctx context.Context) ([]*Mount, error) {
	unlock := m.store.Lock(docName)
	list, err := m.load()
	unlock()
	if err != nil {
		return nil, err
	}
	infos, _ := ReadMountInfo()
	for _, mt := range list {
		m.refresh(ctx, mt, infos)
	}
	if list == nil {
		list = []*Mount{}
	}
	return list, nil
}

func (m *Manager) refresh(ctx context.Context, mt *Mount, infos []MountInfo) {
	mt.Mounted = false
	mt.Status = ""
	for _, mi := range infos {
		if mi.MountPoint == mt.MountPoint && mi.FSType != "autofs" {
			mt.Mounted = true
			mt.Device = mi.Source
			break
		}
	}
	switch mt.Kind {
	case KindDisk:
		if dev, err := ResolveUUID(strings.TrimPrefix(mt.Source, "UUID=")); err == nil {
			mt.Present = true
			mt.Device = dev
		} else {
			mt.Present = false
			mt.Status = "device not present"
		}
	case KindZFS:
		mt.Present = sysutil.RunOK(ctx, "zpool", "list", "-H", mt.Source)
		if !mt.Present {
			mt.Status = "pool not imported"
		}
	default:
		mt.Present = true
	}
	if mt.Mounted {
		if total, used, err := system.DiskUsage(mt.MountPoint); err == nil {
			mt.Total, mt.Used = total, used
		}
	} else if mt.Present && !mt.Automount {
		if active, _ := sysutil.UnitState(ctx, m.unitName(mt)); active == "failed" {
			mt.Status = "mount failed"
		}
	}
	mt.ACL = SupportsPosixACL(mt.FSType)
}

// Get returns one mount.
func (m *Manager) Get(ctx context.Context, id string) (*Mount, error) {
	list, err := m.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, mt := range list {
		if mt.ID == id {
			return mt, nil
		}
	}
	return nil, ErrNotFound
}

// ErrNotFound is returned for unknown mounts.
var ErrNotFound = errors.New("mount not found")

func (m *Manager) unitBase(mt *Mount) string {
	out, err := sysutil.Run(context.Background(), "systemd-escape", "-p", mt.MountPoint)
	if err != nil {
		// manual fallback
		s := strings.Trim(mt.MountPoint, "/")
		return strings.ReplaceAll(s, "/", "-")
	}
	return strings.TrimSpace(out)
}

func (m *Manager) unitName(mt *Mount) string { return m.unitBase(mt) + ".mount" }

func (m *Manager) unitPath(mt *Mount, suffix string) string {
	return filepath.Join(m.cfg.Storage.UnitDir, m.unitBase(mt)+suffix)
}

// defaultOptions returns mount options per filesystem.
func (m *Manager) defaultOptions(fstype string, readOnly bool) (unitType string, opts string) {
	gid := m.gid()
	switch NormalizeFSType(fstype) {
	case "vfat":
		unitType, opts = "vfat", fmt.Sprintf("noatime,uid=0,gid=%d,fmask=0117,dmask=0007,iocharset=utf8,shortname=mixed,flush", gid)
	case "exfat":
		unitType, opts = "exfat", fmt.Sprintf("noatime,uid=0,gid=%d,fmask=0117,dmask=0007,iocharset=utf8", gid)
	case "ntfs":
		if ntfs3Available() {
			unitType, opts = "ntfs3", fmt.Sprintf("noatime,uid=0,gid=%d,fmask=0117,dmask=0007,iocharset=utf8,windows_names", gid)
		} else {
			unitType, opts = "ntfs-3g", fmt.Sprintf("noatime,uid=0,gid=%d,fmask=0117,dmask=0007,windows_names,big_writes", gid)
		}
	case "btrfs":
		unitType, opts = "btrfs", "noatime,compress=zstd"
	case "xfs":
		unitType, opts = "xfs", "noatime"
	case "ext2", "ext3", "ext4":
		unitType, opts = NormalizeFSType(fstype), "noatime,acl"
	case "hfsplus":
		unitType, opts = "hfsplus", fmt.Sprintf("noatime,uid=0,gid=%d,umask=0007", gid)
	default:
		unitType, opts = fstype, "noatime"
	}
	if readOnly {
		opts = "ro," + opts
	}
	return
}

func ntfs3Available() bool {
	if sysutil.FileExists("/sys/module/ntfs3") {
		return true
	}
	return sysutil.RunOK(context.Background(), "modprobe", "ntfs3")
}

// mountPointFor builds a unique mount point from a name.
func (m *Manager) mountPointFor(list []*Mount, name string) (string, string) {
	base := sysutil.SanitizeName(name, "disk")
	candidate := base
	for i := 2; ; i++ {
		taken := false
		mp := filepath.Join(m.cfg.Storage.MountBase, candidate)
		for _, mt := range list {
			if mt.Name == candidate || mt.MountPoint == mp {
				taken = true
				break
			}
		}
		if !taken {
			if mounted, _ := IsMounted(mp); !mounted {
				return candidate, mp
			}
		}
		candidate = fmt.Sprintf("%s-%d", base, i)
	}
}

// Create adds and activates a mount.
func (m *Manager) Create(ctx context.Context, req MountRequest) (*Mount, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	unlock := m.store.Lock(docName)
	defer unlock()
	list, err := m.load()
	if err != nil {
		return nil, err
	}
	mt := &Mount{ID: newID(), Kind: req.Kind, Created: time.Now()}
	switch req.Kind {
	case KindDisk:
		dev := req.Device
		if dev == "" && req.UUID != "" {
			dev, err = ResolveUUID(req.UUID)
			if err != nil {
				return nil, fmt.Errorf("unknown filesystem UUID %s", req.UUID)
			}
		}
		if dev == "" {
			return nil, errors.New("device or uuid required")
		}
		devs, err := ListBlockDevices(ctx)
		if err != nil {
			return nil, err
		}
		bd := FindDevice(devs, dev)
		if bd == nil {
			return nil, fmt.Errorf("device %s not found", dev)
		}
		if bd.System {
			return nil, errors.New("refusing to touch a system device")
		}
		if bd.FSType == "" && BlkidType(ctx, dev) != "" {
			// udev has not picked up a fresh filesystem yet; re-probe and look again.
			RefreshUdev(ctx, dev)
			if devs, err = ListBlockDevices(ctx); err == nil {
				if again := FindDevice(devs, dev); again != nil {
					bd = again
				}
			}
		}
		if bd.FSType == "" || bd.RaidMember || bd.ZFSMember || bd.FSType == "LVM2_member" || bd.FSType == "crypto_LUKS" {
			return nil, fmt.Errorf("device %s has no mountable filesystem (%s)", dev, bd.FSType)
		}
		if len(bd.Mountpoints) > 0 {
			return nil, fmt.Errorf("device %s is already mounted at %s", dev, bd.Mountpoints[0])
		}
		if bd.UUID == "" {
			return nil, fmt.Errorf("device %s has no UUID", dev)
		}
		for _, ex := range list {
			if ex.Source == "UUID="+bd.UUID {
				return nil, fmt.Errorf("filesystem already managed as %q", ex.Name)
			}
		}
		if req.Name == "" {
			req.Name = bd.Label
			if req.Name == "" {
				req.Name = bd.Name
			}
		}
		mt.Source = "UUID=" + bd.UUID
		mt.FSType = NormalizeFSType(bd.FSType)
		mt.Device = dev
	case KindNFS:
		if req.Server == "" || req.Path == "" {
			return nil, errors.New("server and path required")
		}
		mt.Source = fmt.Sprintf("%s:%s", req.Server, req.Path)
		mt.FSType = "nfs"
		mt.Automount = true
		if req.Name == "" {
			req.Name = req.Server + "-" + filepath.Base(req.Path)
		}
	case KindCIFS:
		if req.Server == "" || req.Path == "" {
			return nil, errors.New("server and share required")
		}
		mt.Source = fmt.Sprintf("//%s/%s", req.Server, strings.Trim(req.Path, "/"))
		mt.FSType = "cifs"
		mt.Automount = true
		mt.Username = req.Username
		if req.Name == "" {
			req.Name = req.Server + "-" + strings.Trim(req.Path, "/")
		}
	case KindZFS:
		if req.Pool == "" {
			return nil, errors.New("pool required")
		}
		mt.Source = req.Pool
		mt.FSType = "zfs"
		if req.Name == "" {
			req.Name = req.Pool
		}
	default:
		return nil, fmt.Errorf("unknown mount kind %q", req.Kind)
	}
	mt.Name, mt.MountPoint = m.mountPointFor(list, req.Name)

	switch mt.Kind {
	case KindDisk:
		unitType, opts := m.defaultOptions(mt.FSType, req.ReadOnly)
		if req.Options != "" {
			opts += "," + req.Options
		}
		mt.Options = opts
		if err := m.writeUnits(mt, unitType, nil); err != nil {
			return nil, err
		}
	case KindNFS:
		opts := "nfsvers=4,_netdev,noatime,soft,timeo=150"
		if req.ReadOnly {
			opts = "ro," + opts
		}
		if req.Options != "" {
			opts += "," + req.Options
		}
		mt.Options = opts
		if err := m.writeUnits(mt, "nfs", nil); err != nil {
			return nil, err
		}
	case KindCIFS:
		credFile := filepath.Join(m.cfg.Storage.CredentialsDir, mt.ID)
		cred := fmt.Sprintf("username=%s\npassword=%s\n", req.Username, req.Password)
		if req.Domain != "" {
			cred += "domain=" + req.Domain + "\n"
		}
		if req.Username == "" {
			cred = "username=guest\npassword=\n"
		}
		if err := os.MkdirAll(m.cfg.Storage.CredentialsDir, 0o700); err != nil {
			return nil, err
		}
		if err := sysutil.WriteFileAtomic(credFile, []byte(cred), 0o600); err != nil {
			return nil, err
		}
		gid := m.gid()
		opts := fmt.Sprintf("credentials=%s,_netdev,uid=0,gid=%d,file_mode=0660,dir_mode=0770,iocharset=utf8,nobrl,soft", credFile, gid)
		if req.Username == "" {
			opts += ",guest"
		}
		if req.ReadOnly {
			opts = "ro," + opts
		}
		if req.Options != "" {
			opts += "," + req.Options
		}
		mt.Options = opts
		if err := m.writeUnits(mt, "cifs", nil); err != nil {
			_ = os.Remove(credFile)
			return nil, err
		}
	case KindZFS:
		// ZFS manages its own mounts; set the pool mountpoint.
		if _, err := sysutil.Run(ctx, "zfs", "set", "mountpoint="+mt.MountPoint, mt.Source); err != nil {
			return nil, err
		}
		_, _ = sysutil.Run(ctx, "zfs", "mount", "-a")
	}

	list = append(list, mt)
	if err := m.save(list); err != nil {
		return nil, err
	}
	if mt.Kind != KindZFS {
		if err := m.activate(ctx, mt); err != nil {
			mt.Status = err.Error()
		}
	}
	infos, _ := ReadMountInfo()
	m.refresh(ctx, mt, infos)
	return mt, nil
}

// unitFiles renders the .mount (and optional .automount) unit text.
func (m *Manager) unitFiles(mt *Mount, unitType string) (mountUnit, automountUnit string) {
	var b strings.Builder
	b.WriteString("# Managed by SimpleNAS - do not edit\n[Unit]\n")
	fmt.Fprintf(&b, "Description=SimpleNAS mount %s\n", mt.Name)
	fmt.Fprintf(&b, "X-SimpleNAS-ID=%s\n", mt.ID)
	if mt.Kind == KindNFS || mt.Kind == KindCIFS {
		b.WriteString("After=network-online.target\nWants=network-online.target\n")
	}
	b.WriteString("\n[Mount]\n")
	fmt.Fprintf(&b, "What=%s\nWhere=%s\nType=%s\nOptions=%s\nTimeoutSec=45\n", mt.Source, mt.MountPoint, unitType, mt.Options)
	if !mt.Automount {
		b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	}
	mountUnit = b.String()
	if mt.Automount {
		var a strings.Builder
		a.WriteString("# Managed by SimpleNAS - do not edit\n[Unit]\n")
		fmt.Fprintf(&a, "Description=SimpleNAS automount %s\n", mt.Name)
		fmt.Fprintf(&a, "X-SimpleNAS-ID=%s\n", mt.ID)
		a.WriteString("\n[Automount]\n")
		fmt.Fprintf(&a, "Where=%s\nTimeoutIdleSec=600\n", mt.MountPoint)
		a.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
		automountUnit = a.String()
	}
	return
}

func (m *Manager) writeUnits(mt *Mount, unitType string, _ any) error {
	if err := os.MkdirAll(mt.MountPoint, 0o755); err != nil {
		return err
	}
	mu, au := m.unitFiles(mt, unitType)
	if err := sysutil.WriteFileAtomic(m.unitPath(mt, ".mount"), []byte(mu), 0o644); err != nil {
		return err
	}
	if au != "" {
		if err := sysutil.WriteFileAtomic(m.unitPath(mt, ".automount"), []byte(au), 0o644); err != nil {
			return err
		}
	}
	if p := m.deviceDropIn(mt); p != "" {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := sysutil.WriteFileAtomic(p, []byte(deviceDropInText), 0o644); err != nil {
			return err
		}
	}
	return sysutil.SystemctlDaemonReload(context.Background())
}

// Reconcile re-creates the systemd units of persisted mounts whose unit files
// are missing (after an uninstall/reinstall cycle, for example) and starts
// them, so the saved configuration stays the source of truth.
func (m *Manager) Reconcile(ctx context.Context) error {
	list, err := m.load()
	if err != nil {
		return err
	}
	var errs []error
	for _, mt := range list {
		if mt.Kind == KindZFS {
			continue
		}
		if _, err := os.Stat(m.unitPath(mt, ".mount")); err == nil {
			continue
		}
		unitType := mt.FSType
		if mt.Kind == KindDisk {
			unitType, _ = m.defaultOptions(mt.FSType, false)
		}
		if err := m.writeUnits(mt, unitType, nil); err != nil {
			errs = append(errs, fmt.Errorf("%s: write units: %w", mt.Name, err))
			continue
		}
		if err := m.activate(ctx, mt); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", mt.Name, err))
		}
	}
	return errors.Join(errs...)
}

// deviceDropInText shortens the wait for a disk that is not plugged in at
// boot: systemd would otherwise hold the boot for DefaultDeviceTimeoutSec
// (90 s) before giving up on the mount.
const deviceDropInText = `# Managed by SimpleNAS: do not hold up the boot for an absent USB disk.
[Unit]
JobRunningTimeoutSec=15s
`

// deviceUnitFor returns the systemd device unit behind a UUID= source
// (dev-disk-by\x2duuid-<uuid>.device), or "" for other sources.
func deviceUnitFor(source string) string {
	uuid := strings.TrimPrefix(source, "UUID=")
	if uuid == "" || uuid == source {
		return ""
	}
	out, err := sysutil.Run(context.Background(), "systemd-escape", "-p", "--suffix=device", "/dev/disk/by-uuid/"+uuid)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// deviceDropIn is the path of the per-device drop-in for a disk mount.
func (m *Manager) deviceDropIn(mt *Mount) string {
	if mt.Kind != KindDisk {
		return ""
	}
	u := deviceUnitFor(mt.Source)
	if u == "" {
		return ""
	}
	return filepath.Join(m.cfg.Storage.UnitDir, u+".d", "simplenas.conf")
}

func (m *Manager) activate(ctx context.Context, mt *Mount) error {
	if mt.Automount {
		if err := sysutil.Systemctl(ctx, "enable", "--now", m.unitBase(mt)+".automount"); err != nil {
			return err
		}
		// trigger the first mount so errors surface immediately
		_, _ = sysutil.Run(ctx, "ls", mt.MountPoint)
		return nil
	}
	return sysutil.Systemctl(ctx, "enable", "--now", m.unitName(mt))
}

// Activate (re)mounts a mount that is not currently mounted.
func (m *Manager) Activate(ctx context.Context, id string) error {
	mt, err := m.Get(ctx, id)
	if err != nil {
		return err
	}
	if mt.Kind == KindZFS {
		if !mt.Present {
			if _, err := sysutil.Run(ctx, "zpool", "import", "-f", mt.Source); err != nil {
				return err
			}
		}
		_, err := sysutil.Run(ctx, "zfs", "mount", mt.Source)
		return err
	}
	_ = sysutil.Systemctl(ctx, "reset-failed", m.unitName(mt))
	return m.activate(ctx, mt)
}

// Deactivate unmounts without removing the configuration.
func (m *Manager) Deactivate(ctx context.Context, id string) error {
	mt, err := m.Get(ctx, id)
	if err != nil {
		return err
	}
	return m.deactivate(ctx, mt)
}

func (m *Manager) deactivate(ctx context.Context, mt *Mount) error {
	if mt.Kind == KindZFS {
		_, err := sysutil.Run(ctx, "zfs", "unmount", mt.Source)
		return err
	}
	if mt.Automount {
		_ = sysutil.Systemctl(ctx, "stop", m.unitBase(mt)+".automount")
	}
	if err := sysutil.Systemctl(ctx, "stop", m.unitName(mt)); err != nil {
		if mounted, _ := IsMounted(mt.MountPoint); mounted {
			return err
		}
	}
	return nil
}

// Remove unmounts and deletes a mount configuration. With export set, ZFS
// pools are exported.
func (m *Manager) Remove(ctx context.Context, id string, export bool) (*Mount, error) {
	unlock := m.store.Lock(docName)
	defer unlock()
	list, err := m.load()
	if err != nil {
		return nil, err
	}
	idx := -1
	for i, mt := range list {
		if mt.ID == id {
			idx = i
		}
	}
	if idx < 0 {
		return nil, ErrNotFound
	}
	mt := list[idx]
	infos, _ := ReadMountInfo()
	m.refresh(ctx, mt, infos)
	if err := m.deactivate(ctx, mt); err != nil {
		return nil, fmt.Errorf("unmount: %w", err)
	}
	if mt.Kind == KindZFS {
		if export && mt.Present {
			if _, err := sysutil.Run(ctx, "zpool", "export", mt.Source); err != nil {
				return nil, err
			}
		}
	} else {
		_ = sysutil.Systemctl(ctx, "disable", m.unitName(mt))
		if mt.Automount {
			_ = sysutil.Systemctl(ctx, "disable", m.unitBase(mt)+".automount")
			_ = os.Remove(m.unitPath(mt, ".automount"))
		}
		_ = os.Remove(m.unitPath(mt, ".mount"))
		if p := m.deviceDropIn(mt); p != "" {
			_ = os.Remove(p)
			_ = os.Remove(filepath.Dir(p)) // only when empty
		}
		_ = sysutil.SystemctlDaemonReload(ctx)
	}
	if mt.Kind == KindCIFS {
		_ = os.Remove(filepath.Join(m.cfg.Storage.CredentialsDir, mt.ID))
	}
	if mounted, _ := IsMounted(mt.MountPoint); !mounted {
		_ = os.Remove(mt.MountPoint) // only succeeds when empty
	}
	list = append(list[:idx], list[idx+1:]...)
	if err := m.save(list); err != nil {
		return nil, err
	}
	return mt, nil
}

// Eject powers off a USB disk after all its filesystems are unmounted.
func Eject(ctx context.Context, devPath string) error {
	devs, err := ListBlockDevices(ctx)
	if err != nil {
		return err
	}
	bd := FindDevice(devs, devPath)
	if bd == nil {
		return fmt.Errorf("device %s not found", devPath)
	}
	if bd.System {
		return errors.New("refusing to eject a system device")
	}
	for _, d := range Flatten([]BlockDevice{*bd}) {
		if len(d.Mountpoints) > 0 {
			return fmt.Errorf("%s is still mounted at %s", d.Path, d.Mountpoints[0])
		}
	}
	_, _ = sysutil.Run(ctx, "sync")
	if sysutil.CommandExists("udisksctl") {
		if _, err := sysutil.Run(ctx, "udisksctl", "power-off", "-b", bd.Path); err == nil {
			return nil
		}
	}
	del := filepath.Join("/sys/block", bd.Name, "device", "delete")
	if sysutil.FileExists(del) {
		return os.WriteFile(del, []byte("1\n"), 0o200)
	}
	return errors.New("device cannot be powered off; it is safe to unplug")
}

// UsersGID is a helper default for callers without LDAP access.
func UsersGID() int { return 10000 }
