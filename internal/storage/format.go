package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"simplenas/internal/sysutil"
)

// Filesystem describes a formatting option.
type Filesystem struct {
	Type      string `json:"type"`
	Available bool   `json:"available"`
	PosixACL  bool   `json:"posix_acl"`
	Tool      string `json:"tool"`
	Note      string `json:"note,omitempty"`
}

// SupportedFilesystems lists the filesystems this host can create.
func SupportedFilesystems(ctx context.Context) []Filesystem {
	fs := []Filesystem{
		{Type: "ext4", Tool: "mkfs.ext4"},
		{Type: "xfs", Tool: "mkfs.xfs"},
		{Type: "btrfs", Tool: "mkfs.btrfs"},
		{Type: "zfs", Tool: "zpool", Note: "kernel module required"},
		{Type: "ntfs", Tool: "mkfs.ntfs", Note: "no POSIX ACLs; share permissions only"},
		{Type: "exfat", Tool: "mkfs.exfat", Note: "no POSIX ACLs; share permissions only"},
		{Type: "vfat", Tool: "mkfs.vfat", Note: "max 4 GiB files; no POSIX ACLs"},
	}
	for i := range fs {
		fs[i].PosixACL = SupportsPosixACL(fs[i].Type)
		if fs[i].Type == "zfs" {
			fs[i].Available = ZFSAvailable(ctx)
			continue
		}
		fs[i].Available = sysutil.CommandExists(fs[i].Tool)
	}
	return fs
}

// FormatRequest describes a format operation.
type FormatRequest struct {
	Device string `json:"device"`
	FSType string `json:"fstype"`
	Label  string `json:"label"`
	Name   string `json:"name"` // for zfs: pool name
}

// FormatResult reports the created filesystem.
type FormatResult struct {
	Device string `json:"device"`
	FSType string `json:"fstype"`
	UUID   string `json:"uuid"`
	Label  string `json:"label"`
	Pool   string `json:"pool,omitempty"`
}

// RefreshUdev makes udev re-probe a block device. Some mkfs tools (mkfs.exfat,
// mkfs.vfat) do not cause a change event, so lsblk keeps showing no
// filesystem and /dev/disk/by-uuid has no link until the next replug.
func RefreshUdev(ctx context.Context, dev string) {
	_, _ = sysutil.Run(ctx, "udevadm", "trigger", "--action=change", dev)
	_, _ = sysutil.Run(ctx, "udevadm", "settle")
}

// Format wipes a disk, partition or RAID device and creates a filesystem.
func Format(ctx context.Context, req FormatRequest, managedDevices map[string]string) (*FormatResult, error) {
	devs, err := ListBlockDevices(ctx)
	if err != nil {
		return nil, err
	}
	bd := FindDevice(devs, req.Device)
	if bd == nil {
		return nil, fmt.Errorf("device %s not found", req.Device)
	}
	if bd.System {
		return nil, errors.New("refusing to format a system device")
	}
	if bd.ReadOnly {
		return nil, errors.New("device is read-only")
	}
	for _, d := range Flatten([]BlockDevice{*bd}) {
		if len(d.Mountpoints) > 0 {
			return nil, fmt.Errorf("%s is mounted at %s; unmount first", d.Path, d.Mountpoints[0])
		}
		if id, ok := managedDevices[d.UUID]; ok && d.UUID != "" {
			return nil, fmt.Errorf("%s is used by managed mount %s; remove it first", d.Path, id)
		}
		if d.RaidMember {
			return nil, fmt.Errorf("%s is a RAID member; stop the array first", d.Path)
		}
		if d.ZFSMember || d.FSType == "LVM2_member" || d.FSType == "crypto_LUKS" {
			return nil, fmt.Errorf("%s is in use by %s; release it first", d.Path, d.FSType)
		}
	}
	fstype := strings.ToLower(req.FSType)
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = sysutil.SanitizeName(req.Name, "data")
	}

	// Wipe signatures on children first, then the device.
	for _, d := range Flatten(bd.Children) {
		_, _ = sysutil.Run(ctx, "wipefs", "-a", "-f", d.Path)
	}
	if _, err := sysutil.Run(ctx, "wipefs", "-a", "-f", bd.Path); err != nil {
		return nil, fmt.Errorf("wipe %s: %w", bd.Path, err)
	}
	_, _ = sysutil.Run(ctx, "udevadm", "settle")

	target := bd.Path
	if fstype == "zfs" {
		pool := sysutil.SanitizeName(req.Name, "")
		if pool == "" {
			pool = sysutil.SanitizeName(label, "tank")
		}
		if err := ZFSCreatePool(ctx, pool, []string{bd.Path}, ""); err != nil {
			return nil, err
		}
		return &FormatResult{Device: bd.Path, FSType: "zfs", Label: pool, Pool: pool}, nil
	}
	if bd.Type == "disk" {
		// single GPT partition spanning the disk
		if _, err := sysutil.Run(ctx, "parted", "-s", bd.Path, "mklabel", "gpt", "mkpart", "primary", "1MiB", "100%"); err != nil {
			return nil, fmt.Errorf("partition %s: %w", bd.Path, err)
		}
		_, _ = sysutil.Run(ctx, "partprobe", bd.Path)
		_, _ = sysutil.Run(ctx, "udevadm", "settle")
		target = PartitionPath(bd.Path)
		for i := 0; i < 20 && !sysutil.FileExists(target); i++ {
			time.Sleep(250 * time.Millisecond)
		}
		if !sysutil.FileExists(target) {
			return nil, fmt.Errorf("partition %s did not appear", target)
		}
		_, _ = sysutil.Run(ctx, "wipefs", "-a", "-f", target)
	}
	if err := mkfs(ctx, fstype, target, label); err != nil {
		return nil, err
	}
	RefreshUdev(ctx, target)
	res := &FormatResult{Device: target, FSType: fstype, Label: label}
	for i := 0; i < 20 && res.UUID == ""; i++ {
		res.UUID = BlkidUUID(ctx, target)
		if res.UUID == "" {
			time.Sleep(250 * time.Millisecond)
		}
	}
	return res, nil
}

func mkfs(ctx context.Context, fstype, dev, label string) error {
	var name string
	var args []string
	switch fstype {
	case "ext4":
		name, args = "mkfs.ext4", []string{"-F", "-q", "-L", trunc(label, 16), dev}
	case "xfs":
		name, args = "mkfs.xfs", []string{"-f", "-q", "-L", trunc(label, 12), dev}
	case "btrfs":
		name, args = "mkfs.btrfs", []string{"-f", "-q", "-L", trunc(label, 255), dev}
	case "ntfs":
		name, args = "mkfs.ntfs", []string{"-f", "-q", "-L", trunc(label, 32), dev}
	case "exfat":
		name, args = "mkfs.exfat", []string{"-L", trunc(label, 15), dev}
	case "vfat":
		name, args = "mkfs.vfat", []string{"-F", "32", "-n", strings.ToUpper(trunc(label, 11)), dev}
	default:
		return fmt.Errorf("unsupported filesystem %q", fstype)
	}
	if !sysutil.CommandExists(name) {
		return fmt.Errorf("%s is not installed", name)
	}
	ctx2, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if _, err := sysutil.Run(ctx2, name, args...); err != nil {
		return fmt.Errorf("format %s as %s: %w", dev, fstype, err)
	}
	return nil
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// DiskByPath checks that a path is a block device node.
func DiskByPath(p string) error {
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeDevice == 0 {
		return fmt.Errorf("%s is not a block device", p)
	}
	if !strings.HasPrefix(filepath.Clean(p), "/dev/") {
		return fmt.Errorf("%s is outside /dev", p)
	}
	return nil
}
