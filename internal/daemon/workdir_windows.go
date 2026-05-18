//go:build windows

package daemon

import (
	"errors"
	"path/filepath"
	"sync"

	"golang.org/x/sys/windows"
)

var (
	lockRegistry   = map[string]windows.Handle{}
	lockRegistryMu sync.Mutex
)

func acquireWorkdirLock(workdir string) error {
	lockPath := filepath.Join(workdir, ".brainrot_lock")
	pathPtr, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return err
	}
	// CreateFile with dwShareMode=0 → exclusive open. If another process
	// already holds the file, this returns ERROR_SHARING_VIOLATION.
	h, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // no sharing
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return errors.New("workdir already locked by another run: " + err.Error())
	}
	// Layer LockFileEx on top for byte-range exclusive lock — defense in depth.
	var overlapped windows.Overlapped
	if err := windows.LockFileEx(
		h,
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &overlapped,
	); err != nil {
		_ = windows.CloseHandle(h)
		return errors.New("workdir already locked by another run: " + err.Error())
	}
	lockRegistryMu.Lock()
	lockRegistry[workdir] = h
	lockRegistryMu.Unlock()
	return nil
}

func releaseWorkdirLock(workdir string) {
	lockRegistryMu.Lock()
	h, ok := lockRegistry[workdir]
	delete(lockRegistry, workdir)
	lockRegistryMu.Unlock()
	if !ok {
		return
	}
	_ = windows.CloseHandle(h)
}
