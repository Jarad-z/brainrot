//go:build !windows

package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

// lockRegistry maps workdir → *os.File of the held lock, so releaseWorkdirLock
// can close the right fd. Keyed by absolute workdir path.
var (
	lockRegistry   = map[string]*os.File{}
	lockRegistryMu sync.Mutex
)

func acquireWorkdirLock(workdir string) error {
	lockPath := filepath.Join(workdir, ".brainrot_lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errors.New("workdir already locked by another run")
		}
		return err
	}
	lockRegistryMu.Lock()
	lockRegistry[workdir] = f
	lockRegistryMu.Unlock()
	return nil
}

func releaseWorkdirLock(workdir string) {
	lockRegistryMu.Lock()
	f, ok := lockRegistry[workdir]
	delete(lockRegistry, workdir)
	lockRegistryMu.Unlock()
	if !ok {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}
