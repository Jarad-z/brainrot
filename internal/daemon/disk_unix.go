//go:build !windows

package daemon

import "syscall"

// hasEnoughDiskSpace returns true if free space on the path's volume >= minFreeBytes.
func hasEnoughDiskSpace(path string) bool {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return true
	}
	free := uint64(s.Bavail) * uint64(s.Bsize)
	return free >= minFreeBytes
}
