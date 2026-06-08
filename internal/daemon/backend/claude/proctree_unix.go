//go:build !windows

package claude

import (
	"os/exec"
	"syscall"
)

// configureProcAttr puts the child in its OWN process group so we can later
// signal the whole group (the child + every descendant that didn't detach).
// Must be set BEFORE cmd.Start().
func configureProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

type unixKiller struct{ pgid int }

// newProcessKiller returns a killer that terminates the child's process group.
func newProcessKiller() *unixKiller { return &unixKiller{} }

func (k *unixKiller) assign(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	// With Setpgid=true and no Pgid set, the child's pgid == its pid.
	k.pgid = cmd.Process.Pid
	return nil
}

func (k *unixKiller) kill() {
	if k.pgid <= 0 {
		return
	}
	// Negative pid → signal the entire process group.
	_ = syscall.Kill(-k.pgid, syscall.SIGKILL)
}
