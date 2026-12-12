// Package storage discovers block devices and manages mounts, formatting,
// ZFS pools and remote NFS/CIFS mounts.
package storage

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// MountInfo is one line of /proc/self/mountinfo.
type MountInfo struct {
	MountPoint string
	FSType     string
	Source     string
	Options    string
}

// ReadMountInfo parses /proc/self/mountinfo.
func ReadMountInfo() ([]MountInfo, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []MountInfo
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		out = append(out, parseMountInfoLine(sc.Text())...)
	}
	return out, sc.Err()
}

func parseMountInfoLine(line string) []MountInfo {
	// 36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
	pre, post, ok := strings.Cut(line, " - ")
	if !ok {
		return nil
	}
	pf := strings.Fields(pre)
	qf := strings.Fields(post)
	if len(pf) < 6 || len(qf) < 2 {
		return nil
	}
	mi := MountInfo{MountPoint: unescapeMount(pf[4]), FSType: qf[0], Source: unescapeMount(qf[1])}
	if len(qf) > 2 {
		mi.Options = qf[2]
	}
	return []MountInfo{mi}
}

func unescapeMount(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

// MountOf returns the mount holding path (longest matching mount point).
func MountOf(path string) (MountInfo, bool) {
	infos, err := ReadMountInfo()
	if err != nil {
		return MountInfo{}, false
	}
	return mountOf(infos, path)
}

func mountOf(infos []MountInfo, path string) (MountInfo, bool) {
	path = filepath.Clean(path)
	var best MountInfo
	found := false
	for _, mi := range infos {
		mp := mi.MountPoint
		if path == mp || mp == "/" || strings.HasPrefix(path, strings.TrimSuffix(mp, "/")+"/") {
			if !found || len(mp) > len(best.MountPoint) {
				best = mi
				found = true
			}
		}
	}
	return best, found
}

// IsMounted reports whether a mount point is active (autofs counts as not).
func IsMounted(mountPoint string) (bool, string) {
	infos, err := ReadMountInfo()
	if err != nil {
		return false, ""
	}
	mp := filepath.Clean(mountPoint)
	for _, mi := range infos {
		if mi.MountPoint == mp && mi.FSType != "autofs" {
			return true, mi.FSType
		}
	}
	return false, ""
}

// SupportsPosixACL reports whether a filesystem type stores POSIX ACLs.
func SupportsPosixACL(fstype string) bool {
	switch strings.ToLower(fstype) {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "jfs", "f2fs", "reiserfs", "gfs2", "ocfs2":
		return true
	}
	return false
}

// SupportsXattr reports whether extended attributes (needed by Samba's
// streams_xattr/fruit modules) work on the filesystem.
func SupportsXattr(fstype string) bool {
	switch strings.ToLower(fstype) {
	case "vfat", "msdos", "exfat", "fuseblk", "ntfs", "ntfs3", "iso9660", "udf", "hfsplus":
		return false
	}
	return true
}

// NormalizeFSType maps kernel names to the UI's canonical set.
func NormalizeFSType(fs string) string {
	switch strings.ToLower(fs) {
	case "ntfs3", "fuseblk":
		return "ntfs"
	case "msdos":
		return "vfat"
	}
	return strings.ToLower(fs)
}
