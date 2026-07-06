//go:build windows

package claude

import (
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// configureProcAttr requests a new process group for the child so a Ctrl-Break
// wouldn't propagate to the daemon; the actual tree kill is done via a Job
// Object (see windowsKiller). Must be set BEFORE cmd.Start(). exec.Cmd.SysProcAttr
// is *syscall.SysProcAttr, so use the syscall type here, not the x/sys alias.
func configureProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

type windowsKiller struct{ job windows.Handle }

func newProcessKiller() *windowsKiller { return &windowsKiller{} }

// assign creates a Job Object set to kill all member processes when the job
// handle is closed, then assigns the started child to it. Windows jobs are
// inherited by child processes, so claude.exe's tool children join the same job
// and are terminated together.
func (k *windowsKiller) assign(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return err
	}
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return err
	}
	defer func() { _ = windows.CloseHandle(ph) }()
	if err := windows.AssignProcessToJobObject(job, ph); err != nil {
		_ = windows.CloseHandle(job)
		return err
	}
	k.job = job
	return nil
}

// kill terminates every process in the job and closes the handle (which, with
// KILL_ON_JOB_CLOSE, also reaps stragglers). Safe to call multiple times.
func (k *windowsKiller) kill() {
	if k.job == 0 {
		return
	}
	_ = windows.TerminateJobObject(k.job, 1)
	_ = windows.CloseHandle(k.job)
	k.job = 0
}
