//go:build !linux

package system

import "errors"

// DiskUsage is only implemented on Linux.
func DiskUsage(path string) (total, used uint64, err error) {
	return 0, 0, errors.New("disk usage unsupported on this platform")
}
