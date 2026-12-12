package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"simplenas/internal/sysutil"
)

// BlockDevice is one node of the lsblk tree, enriched with SimpleNAS flags.
type BlockDevice struct {
	Name        string        `json:"name"`
	Path        string        `json:"path"`
	Type        string        `json:"type"`
	Size        uint64        `json:"size"`
	FSType      string        `json:"fstype"`
	FSSize      uint64        `json:"fssize,omitempty"`
	FSUsed      uint64        `json:"fsused,omitempty"`
	Label       string        `json:"label"`
	UUID        string        `json:"uuid"`
	PartType    string        `json:"parttype,omitempty"`
	PTType      string        `json:"pttype,omitempty"`
	Model       string        `json:"model"`
	Vendor      string        `json:"vendor"`
	Serial      string        `json:"serial"`
	Transport   string        `json:"tran"`
	Removable   bool          `json:"removable"`
	Hotplug     bool          `json:"hotplug"`
	ReadOnly    bool          `json:"ro"`
	Mountpoints []string      `json:"mountpoints"`
	Parent      string        `json:"parent,omitempty"`
	Children    []BlockDevice `json:"children"`

	USB        bool   `json:"usb"`
	System     bool   `json:"system"`
	RaidMember bool   `json:"raid_member"`
	ZFSMember  bool   `json:"zfs_member"`
	Managed    string `json:"managed,omitempty"` // SimpleNAS mount id using this device
	InUse      bool   `json:"in_use"`            // mounted, raid/zfs member, or holds children in use
}

// flexible JSON types: lsblk emits booleans/numbers as strings on old versions.
type flexBool bool
type flexUint uint64

func (b *flexBool) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(data), `"`)
	*b = flexBool(s == "1" || s == "true")
	return nil
}

func (u *flexUint) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(data), `"`)
	if s == "" || s == "null" {
		*u = 0
		return nil
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return nil // ignore odd values
	}
	*u = flexUint(v)
	return nil
}

type lsblkNode struct {
	Name        string      `json:"name"`
	Path        string      `json:"path"`
	Type        string      `json:"type"`
	Size        flexUint    `json:"size"`
	FSType      *string     `json:"fstype"`
	FSSize      flexUint    `json:"fssize"`
	FSUsed      flexUint    `json:"fsused"`
	Label       *string     `json:"label"`
	UUID        *string     `json:"uuid"`
	PartType    *string     `json:"parttypename"`
	PTType      *string     `json:"pttype"`
	Model       *string     `json:"model"`
	Vendor      *string     `json:"vendor"`
	Serial      *string     `json:"serial"`
	Tran        *string     `json:"tran"`
	RM          flexBool    `json:"rm"`
	Hotplug     flexBool    `json:"hotplug"`
	RO          flexBool    `json:"ro"`
	Mountpoints []*string   `json:"mountpoints"`
	Mountpoint  *string     `json:"mountpoint"`
	PKName      *string     `json:"pkname"`
	Children    []lsblkNode `json:"children"`
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}

var systemMounts = map[string]bool{"/": true, "/boot": true, "/boot/firmware": true, "/boot/efi": true, "[SWAP]": true, "/usr": true, "/var": true}

func convert(n lsblkNode, parent string) BlockDevice {
	d := BlockDevice{
		Name: n.Name, Path: n.Path, Type: n.Type, Size: uint64(n.Size),
		FSType: str(n.FSType), FSSize: uint64(n.FSSize), FSUsed: uint64(n.FSUsed),
		Label: str(n.Label), UUID: str(n.UUID), PartType: str(n.PartType), PTType: str(n.PTType),
		Model: str(n.Model), Vendor: str(n.Vendor), Serial: str(n.Serial), Transport: str(n.Tran),
		Removable: bool(n.RM), Hotplug: bool(n.Hotplug), ReadOnly: bool(n.RO),
		Parent: parent, Mountpoints: []string{}, Children: []BlockDevice{},
	}
	if d.Path == "" {
		d.Path = "/dev/" + d.Name
	}
	for _, mp := range n.Mountpoints {
		if s := str(mp); s != "" {
			d.Mountpoints = append(d.Mountpoints, s)
		}
	}
	if len(d.Mountpoints) == 0 && str(n.Mountpoint) != "" {
		d.Mountpoints = append(d.Mountpoints, str(n.Mountpoint))
	}
	d.USB = d.Transport == "usb"
	d.RaidMember = d.FSType == "linux_raid_member"
	d.ZFSMember = d.FSType == "zfs_member"
	for _, mp := range d.Mountpoints {
		if systemMounts[mp] {
			d.System = true
		}
	}
	d.InUse = len(d.Mountpoints) > 0 || d.RaidMember || d.ZFSMember
	for _, c := range n.Children {
		cd := convert(c, d.Name)
		if cd.System {
			d.System = true
		}
		if cd.InUse {
			d.InUse = true
		}
		if cd.USB {
			d.USB = true
		}
		d.Children = append(d.Children, cd)
	}
	if parent != "" && !d.USB {
		// transport is only reported on the disk; propagate later via parent flag
	}
	return d
}

func propagateUSB(d *BlockDevice, usb bool) {
	if usb {
		d.USB = true
	}
	for i := range d.Children {
		propagateUSB(&d.Children[i], d.USB)
	}
}

// ListBlockDevices returns the device tree. Loop and rom devices are hidden
// unless SIMPLENAS_SHOW_LOOP is set (useful on test VMs).
func ListBlockDevices(ctx context.Context) ([]BlockDevice, error) {
	cols := "NAME,PATH,TYPE,SIZE,FSTYPE,FSSIZE,FSUSED,LABEL,UUID,PARTTYPENAME,PTTYPE,MODEL,VENDOR,SERIAL,TRAN,RM,HOTPLUG,RO,MOUNTPOINTS,PKNAME"
	out, err := sysutil.Run(ctx, "lsblk", "-J", "-b", "-o", cols)
	if err != nil {
		// older util-linux without MOUNTPOINTS
		cols = strings.Replace(cols, "MOUNTPOINTS", "MOUNTPOINT", 1)
		out, err = sysutil.Run(ctx, "lsblk", "-J", "-b", "-o", cols)
		if err != nil {
			return nil, fmt.Errorf("lsblk: %w", err)
		}
	}
	var parsed struct {
		Blockdevices []lsblkNode `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		return nil, fmt.Errorf("parse lsblk: %w", err)
	}
	showLoop := os.Getenv("SIMPLENAS_SHOW_LOOP") != ""
	devs := make([]BlockDevice, 0, len(parsed.Blockdevices))
	for _, n := range parsed.Blockdevices {
		if (n.Type == "loop" && !showLoop) || n.Type == "rom" || strings.HasPrefix(n.Name, "zram") || strings.HasPrefix(n.Name, "ram") {
			continue
		}
		if n.Type == "loop" && n.FSType == nil && len(n.Children) == 0 && showLoop {
			// empty loop device: still show when explicitly requested
		}
		d := convert(n, "")
		propagateUSB(&d, d.USB)
		devs = append(devs, d)
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].Name < devs[j].Name })
	return devs, nil
}

// FindDevice returns the node for a device path (e.g. /dev/sdb1).
func FindDevice(devs []BlockDevice, path string) *BlockDevice {
	path = filepath.Clean(path)
	for i := range devs {
		if devs[i].Path == path {
			return &devs[i]
		}
		if c := FindDevice(devs[i].Children, path); c != nil {
			return c
		}
	}
	return nil
}

// Flatten returns all nodes depth-first.
func Flatten(devs []BlockDevice) []BlockDevice {
	var out []BlockDevice
	for _, d := range devs {
		out = append(out, d)
		out = append(out, Flatten(d.Children)...)
	}
	return out
}

// ResolveUUID returns the device path for a filesystem UUID.
func ResolveUUID(uuid string) (string, error) {
	p, err := filepath.EvalSymlinks("/dev/disk/by-uuid/" + uuid)
	if err != nil {
		return "", err
	}
	return p, nil
}

// BlkidUUID returns the filesystem UUID of a device.
func BlkidUUID(ctx context.Context, dev string) string {
	out, err := sysutil.Run(ctx, "blkid", "-o", "value", "-s", "UUID", dev)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// BlkidType returns the filesystem type of a device.
func BlkidType(ctx context.Context, dev string) string {
	out, err := sysutil.Run(ctx, "blkid", "-o", "value", "-s", "TYPE", dev)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// PartitionPath returns the first partition path for a disk device.
func PartitionPath(disk string) string {
	base := filepath.Base(disk)
	last := base[len(base)-1]
	if last >= '0' && last <= '9' {
		return disk + "p1"
	}
	return disk + "1"
}
