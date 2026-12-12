//go:build linux

package system

import "syscall"

// DiskUsage returns total and used bytes of the filesystem holding path.
func DiskUsage(path string) (total, used uint64, err error) {
	var st syscall.Statfs_t
	if err = syscall.Statfs(path, &st); err != nil {
		return
	}
	bs := uint64(st.Bsize)
	total = st.Blocks * bs
	free := st.Bfree * bs
	used = total - free
	return
}
