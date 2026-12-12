package storage

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"simplenas/internal/sysutil"
)

// ZFSPool summarizes a pool.
type ZFSPool struct {
	Name       string   `json:"name"`
	Size       uint64   `json:"size"`
	Alloc      uint64   `json:"alloc"`
	Free       uint64   `json:"free"`
	Health     string   `json:"health"`
	Mountpoint string   `json:"mountpoint"`
	Imported   bool     `json:"imported"`
	Devices    []string `json:"devices"`
}

// ZFSAvailable reports whether ZFS tools and the kernel module are usable.
func ZFSAvailable(ctx context.Context) bool {
	if !sysutil.CommandExists("zpool") {
		return false
	}
	if sysutil.FileExists("/sys/module/zfs") {
		return true
	}
	return sysutil.RunOK(ctx, "modprobe", "zfs")
}

// ZFSListPools lists imported pools.
func ZFSListPools(ctx context.Context) ([]ZFSPool, error) {
	if !ZFSAvailable(ctx) {
		return []ZFSPool{}, nil
	}
	out, err := sysutil.Run(ctx, "zpool", "list", "-H", "-p", "-o", "name,size,alloc,free,health")
	if err != nil {
		return nil, err
	}
	pools := []ZFSPool{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		p := ZFSPool{Name: f[0], Health: f[4], Imported: true, Devices: []string{}}
		p.Size, _ = strconv.ParseUint(f[1], 10, 64)
		p.Alloc, _ = strconv.ParseUint(f[2], 10, 64)
		p.Free, _ = strconv.ParseUint(f[3], 10, 64)
		if mp, err := sysutil.Run(ctx, "zfs", "get", "-H", "-o", "value", "mountpoint", p.Name); err == nil {
			p.Mountpoint = strings.TrimSpace(mp)
		}
		if st, err := sysutil.Run(ctx, "zpool", "list", "-H", "-v", "-P", p.Name); err == nil {
			for _, l := range strings.Split(st, "\n")[1:] {
				ff := strings.Fields(l)
				if len(ff) > 0 && strings.HasPrefix(ff[0], "/dev/") {
					p.Devices = append(p.Devices, ff[0])
				}
			}
		}
		pools = append(pools, p)
	}
	return pools, nil
}

// ZFSImportable lists pools found on attached devices but not imported.
func ZFSImportable(ctx context.Context) ([]ZFSPool, error) {
	if !ZFSAvailable(ctx) {
		return []ZFSPool{}, nil
	}
	out, _ := sysutil.Run(ctx, "zpool", "import") // exits 1 when nothing found
	pools := []ZFSPool{}
	var cur *ZFSPool
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "pool:"):
			if cur != nil {
				pools = append(pools, *cur)
			}
			cur = &ZFSPool{Name: strings.TrimSpace(strings.TrimPrefix(line, "pool:")), Devices: []string{}}
		case strings.HasPrefix(line, "state:") && cur != nil:
			cur.Health = strings.TrimSpace(strings.TrimPrefix(line, "state:"))
		}
	}
	if cur != nil {
		pools = append(pools, *cur)
	}
	return pools, nil
}

// ZFSCreatePool creates a pool on the given devices.
func ZFSCreatePool(ctx context.Context, name string, devices []string, mountpoint string) error {
	if !ZFSAvailable(ctx) {
		return fmt.Errorf("ZFS is not available on this system")
	}
	args := []string{"create", "-f", "-o", "ashift=12",
		"-O", "compression=lz4", "-O", "acltype=posixacl", "-O", "xattr=sa", "-O", "atime=off", "-O", "normalization=formD"}
	if mountpoint != "" {
		args = append(args, "-m", mountpoint)
	}
	args = append(args, name)
	args = append(args, devices...)
	if _, err := sysutil.Run(ctx, "zpool", args...); err != nil {
		return fmt.Errorf("zpool create: %w", err)
	}
	return nil
}

// ZFSImport imports a pool by name.
func ZFSImport(ctx context.Context, name string) error {
	_, err := sysutil.Run(ctx, "zpool", "import", "-f", name)
	return err
}

// ZFSExport exports a pool.
func ZFSExport(ctx context.Context, name string) error {
	_, err := sysutil.Run(ctx, "zpool", "export", name)
	return err
}

// ZFSDestroy destroys a pool (data loss!).
func ZFSDestroy(ctx context.Context, name string) error {
	_, err := sysutil.Run(ctx, "zpool", "destroy", "-f", name)
	return err
}
