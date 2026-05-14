//go:build windows

package daemon

import (
	"syscall"
	"unsafe"
)

// hasEnoughDiskSpace returns true if free space on the path's volume >= minFreeBytes.
func hasEnoughDiskSpace(path string) bool {
	kernel32, err := syscall.LoadDLL("kernel32.dll")
	if err != nil {
		return true
	}
	proc, err := kernel32.FindProc("GetDiskFreeSpaceExW")
	if err != nil {
		return true
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return true
	}
	var freeAvailable, totalBytes, totalFree uint64
	r, _, _ := proc.Call(
		uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvailable)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r == 0 {
		return true
	}
	return freeAvailable >= minFreeBytes
}
