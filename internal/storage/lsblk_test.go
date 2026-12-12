package storage

import (
	"encoding/json"
	"testing"
)

const sampleLsblk = `{"blockdevices": [
 {"name":"mmcblk0","path":"/dev/mmcblk0","type":"disk","size":"62537072640","fstype":null,"fssize":null,"fsused":null,"label":null,"uuid":null,"parttypename":null,"pttype":"dos","model":null,"vendor":null,"serial":"0x1234","tran":null,"rm":"0","hotplug":"0","ro":"0","mountpoints":[null],"pkname":null,
  "children":[
   {"name":"mmcblk0p1","path":"/dev/mmcblk0p1","type":"part","size":"536870912","fstype":"vfat","label":"system-boot","uuid":"1234-ABCD","parttypename":"W95 FAT32 (LBA)","pttype":"dos","tran":null,"rm":"0","hotplug":"0","ro":"0","mountpoints":["/boot/firmware"],"pkname":"mmcblk0"},
   {"name":"mmcblk0p2","path":"/dev/mmcblk0p2","type":"part","size":"62000000000","fstype":"ext4","label":"writable","uuid":"abcd","parttypename":"Linux","pttype":"dos","tran":null,"rm":"0","hotplug":"0","ro":"0","mountpoints":["/"],"pkname":"mmcblk0"}]},
 {"name":"sda","path":"/dev/sda","type":"disk","size":1000204886016,"fstype":null,"label":null,"uuid":null,"pttype":"gpt","model":"Elements 25A3","vendor":"WD","serial":"WX1","tran":"usb","rm":false,"hotplug":true,"ro":false,"mountpoints":[null],"pkname":null,
  "children":[{"name":"sda1","path":"/dev/sda1","type":"part","size":1000203091968,"fstype":"ext4","label":"data","uuid":"dead-beef","pttype":"gpt","tran":null,"rm":false,"hotplug":true,"ro":false,"mountpoints":[null],"pkname":"sda"}]},
 {"name":"loop0","path":"/dev/loop0","type":"loop","size":4096,"mountpoints":["/snap/x"]}
]}`

func TestConvertLsblk(t *testing.T) {
	var parsed struct {
		Blockdevices []lsblkNode `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(sampleLsblk), &parsed); err != nil {
		t.Fatal(err)
	}
	var devs []BlockDevice
	for _, n := range parsed.Blockdevices {
		if n.Type == "loop" {
			continue
		}
		d := convert(n, "")
		propagateUSB(&d, d.USB)
		devs = append(devs, d)
	}
	if len(devs) != 2 {
		t.Fatalf("want 2 devices, got %d", len(devs))
	}
	sd := devs[0]
	if !sd.System || sd.Size != 62537072640 || len(sd.Children) != 2 || !sd.InUse {
		t.Fatalf("mmcblk0 flags wrong: %+v", sd)
	}
	usb := devs[1]
	if !usb.USB || usb.System || usb.InUse || !usb.Children[0].USB || usb.Children[0].UUID != "dead-beef" {
		t.Fatalf("sda flags wrong: %+v", usb)
	}
	if FindDevice(devs, "/dev/sda1") == nil || FindDevice(devs, "/dev/sdz") != nil {
		t.Fatal("FindDevice failed")
	}
	if PartitionPath("/dev/sda") != "/dev/sda1" || PartitionPath("/dev/nvme0n1") != "/dev/nvme0n1p1" || PartitionPath("/dev/md127") != "/dev/md127p1" {
		t.Fatal("PartitionPath wrong")
	}
}

func TestMountOf(t *testing.T) {
	infos := []MountInfo{
		{MountPoint: "/", FSType: "ext4"},
		{MountPoint: "/media/simplenas/data", FSType: "xfs"},
		{MountPoint: "/media/simplenas/data2", FSType: "vfat"},
	}
	mi, ok := mountOf(infos, "/media/simplenas/data/sub/dir")
	if !ok || mi.FSType != "xfs" {
		t.Fatalf("got %+v %v", mi, ok)
	}
	mi, ok = mountOf(infos, "/media/simplenas/data2")
	if !ok || mi.FSType != "vfat" {
		t.Fatalf("got %+v %v", mi, ok)
	}
	mi, ok = mountOf(infos, "/srv/homes")
	if !ok || mi.FSType != "ext4" {
		t.Fatalf("got %+v %v", mi, ok)
	}
	line := `36 35 98:0 / /media/simplenas/my\040disk rw,noatime shared:1 - ext4 /dev/sdb1 rw,errors=continue`
	p := parseMountInfoLine(line)
	if len(p) != 1 || p[0].MountPoint != "/media/simplenas/my disk" || p[0].FSType != "ext4" || p[0].Source != "/dev/sdb1" {
		t.Fatalf("parse failed: %+v", p)
	}
}

func TestACLSupport(t *testing.T) {
	if !SupportsPosixACL("ext4") || !SupportsPosixACL("zfs") || SupportsPosixACL("vfat") || SupportsPosixACL("ntfs3") {
		t.Fatal("acl support table wrong")
	}
	if SupportsXattr("exfat") || !SupportsXattr("btrfs") {
		t.Fatal("xattr table wrong")
	}
	if NormalizeFSType("ntfs3") != "ntfs" || NormalizeFSType("msdos") != "vfat" {
		t.Fatal("normalize wrong")
	}
}
