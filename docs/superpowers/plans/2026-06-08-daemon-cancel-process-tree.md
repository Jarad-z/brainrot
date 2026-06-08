# Daemon Cancel Process-Tree Kill — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or executing-plans to implement task-by-task. Steps use checkbox (`- [ ]`).

**Goal:** When a run is canceled (or the daemon kills its agent for any reason), kill the agent's **entire process tree**, not just the direct `claude.exe`, so no orphaned child process keeps the card's workdir locked and bricks every subsequent run with "workdir busy".

**Architecture:** The claude backend spawns `claude.exe` via `exec.CommandContext(ctx, ...)` with `cmd.Dir = workdir`. On ctx-cancel, Go's stdlib kills only the direct child. `claude.exe` spawns its own tool children (bash, node, ffmpeg, python, MCP servers), which inherit CWD=workdir and keep directory/file handles open. The next run's `acquireWorkdirLock` (CreateFile dwShareMode=0 on `.brainrot_lock`) then fails with ERROR_SHARING_VIOLATION. Fix: group the child + descendants and kill the whole group on cancel/exit — Windows **Job Object** (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` + `TerminateJobObject`), Unix **process group** (`Setpgid` + `kill(-pgid)`).

**Tech Stack:** Go 1.25.3, `golang.org/x/sys/windows` (already a dep), `os/exec`, `syscall`. Cross-platform via build-tagged files (`*_windows.go` / `*_unix.go`), mirroring the existing `internal/daemon/workdir_{windows,unix}.go` split.

---

## Root cause (verified by live debugging)

- `internal/daemon/backend/claude/claude.go:147` — `cmd := exec.CommandContext(ctx, c.BinaryPath, args...)`, `cmd.Dir = workdir` (line 148).
- On cancel, `CommandContext` calls `cmd.Process.Kill()` = direct child only. `claude.exe`'s tool subprocesses are orphaned with CWD=workdir.
- Daemon DOES release its own `.brainrot_lock` handle (runner.go:154 + deferred :43), but the orphan tree still holds handles in the workdir dir → next run's `acquireWorkdirLock` (workdir_windows.go:26, `CreateFile` dwShareMode=0) returns ERROR_SHARING_VIOLATION → `prepareWorkdir` retries 10s (workdir.go:84-104) → "workdir busy" → run fails, card bricked until orphans die.
- Observed: orphan `claude.exe` PID 4092 (`-p --output-format stream-json ... --add-dir ...\.brainrot-fe2\...`) survived a canceled run and held the lock; killing it freed the workdir.
- No process-group / Job Object handling exists anywhere in `internal/daemon/` today.

## File structure

- `internal/daemon/backend/claude/proctree_windows.go` (new) — `configureProcAttr(cmd)` (no-op marker) + `newProcessKiller(cmd) processKiller` returning a Windows Job-Object-backed killer.
- `internal/daemon/backend/claude/proctree_unix.go` (new) — same interface, process-group-backed.
- `internal/daemon/backend/claude/claude.go` (modify) — stop relying on `CommandContext`'s implicit kill for tree teardown; assign the child to the group/job right after Start, and kill the whole tree when ctx is canceled or Execute returns.
- `internal/daemon/backend/claude/proctree_test.go` (new) — spawns a process that itself spawns a long-lived grandchild, cancels, asserts the grandchild dies (the regression test).

### Cross-platform interface (both files implement this)
```go
// processKiller kills the whole process tree of a started command.
type processKiller interface {
	// assign must be called once, immediately after cmd.Start(), to bind the
	// running child (and its future descendants) to the OS grouping primitive.
	assign(cmd *exec.Cmd) error
	// kill terminates the entire tree. Safe to call multiple times.
	kill()
}
```

---

## Task 1: Unix process-group killer

**Files:**
- Create: `internal/daemon/backend/claude/proctree_unix.go`

- [ ] **Step 1: Write the unix implementation**

```go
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
```

- [ ] **Step 2: Build (unix is not the dev host, so just vet the file parses)**

Run: `cd backend && GOOS=linux go build ./internal/daemon/backend/claude/`
Expected: compiles (cross-compile check; no run needed).

- [ ] **Step 3: Commit**

```bash
git add internal/daemon/backend/claude/proctree_unix.go
git commit -m "feat(daemon): unix process-group killer for agent subprocess trees"
```

---

## Task 2: Windows Job-Object killer

**Files:**
- Create: `internal/daemon/backend/claude/proctree_windows.go`

- [ ] **Step 1: Write the windows implementation**

Use a Job Object with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` so even if our explicit `TerminateJobObject` is missed (panic), closing the handle still reaps the tree. Assign the running child to the job after Start.

```go
//go:build windows

package claude

import (
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// configureProcAttr requests a new process group for the child on Windows so a
// Ctrl-Break wouldn't propagate to the daemon; the actual tree kill is done via
// a Job Object (see windowsKiller). Must be set BEFORE cmd.Start().
// NOTE: exec.Cmd.SysProcAttr is *syscall.SysProcAttr (stdlib); use the syscall
// type + syscall.CREATE_NEW_PROCESS_GROUP, not the x/sys/windows alias, so the
// field assignment typechecks against exec.Cmd.
func configureProcAttr(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}

type windowsKiller struct{ job windows.Handle }

func newProcessKiller() *windowsKiller { return &windowsKiller{} }

// assign creates a Job Object configured to kill all member processes when the
// job handle is closed, then assigns the started child to it. Because Windows
// jobs are inherited by child processes by default, claude.exe's tool children
// join the same job and are terminated together.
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
	defer windows.CloseHandle(ph)
	if err := windows.AssignProcessToJobObject(job, ph); err != nil {
		_ = windows.CloseHandle(job)
		return err
	}
	k.job = job
	return nil
}

// kill terminates every process in the job and closes the handle (which, with
// KILL_ON_JOB_CLOSE, also reaps any stragglers). Safe to call multiple times.
func (k *windowsKiller) kill() {
	if k.job == 0 {
		return
	}
	_ = windows.TerminateJobObject(k.job, 1)
	_ = windows.CloseHandle(k.job)
	k.job = 0
}
```

NOTE for implementer: verify these symbols exist in the project's `golang.org/x/sys v0.44.0`: `CreateJobObject`, `SetInformationJobObject`, `AssignProcessToJobObject`, `TerminateJobObject`, `JobObjectExtendedLimitInformation`, `JOBOBJECT_EXTENDED_LIMIT_INFORMATION`, `JOBOBJECT_BASIC_LIMIT_INFORMATION`, `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, `OpenProcess`, `PROCESS_SET_QUOTA`, `PROCESS_TERMINATE`, `SysProcAttr.CreationFlags`, `CREATE_NEW_PROCESS_GROUP`. If `SetInformationJobObject` has a different signature in this version (some versions return only error, or take a pointer differently), adapt to the actual signature — `go doc golang.org/x/sys/windows.SetInformationJobObject`. If any symbol is missing, STOP and report (do not invent).

- [ ] **Step 2: Build (native Windows host)**

Run: `cd backend && go build ./internal/daemon/backend/claude/`
Expected: compiles. If a symbol/signature mismatch, fix per the actual `go doc` and rebuild.

- [ ] **Step 3: Commit**

```bash
git add internal/daemon/backend/claude/proctree_windows.go
git commit -m "feat(daemon): windows Job-Object killer for agent subprocess trees"
```

---

## Task 3: Wire the killer into Execute

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go`

- [ ] **Step 1: Set the proc attr before Start, assign the killer after Start, kill on ctx-cancel/return**

In `Execute`, around line 147. Currently:
```go
	cmd := exec.CommandContext(ctx, c.BinaryPath, args...)
	cmd.Dir = workdir
```
Change to also configure the process group BEFORE start:
```go
	cmd := exec.CommandContext(ctx, c.BinaryPath, args...)
	cmd.Dir = workdir
	configureProcAttr(cmd) // own process group / job so we can kill the whole tree
```

After `cmd.Start()` succeeds (currently line 238-240), assign the killer and arm a goroutine that kills the tree when ctx is canceled. Add right after the existing `if err := cmd.Start(); err != nil { return err }`:
```go
	killer := newProcessKiller()
	if err := killer.assign(cmd); err != nil {
		log.Printf("claude.Execute: assign process killer run=%s: %v", task.RunID, err)
	}
	// Kill the WHOLE tree when the context is canceled. exec.CommandContext's
	// own cancel only kills the direct child (claude.exe); its tool children
	// (bash/node/ffmpeg/MCP) would survive with the workdir as CWD and keep the
	// .brainrot_lock held, bricking the next run with "workdir busy". This
	// goroutine ensures the descendants die too. It also fires on normal
	// completion (ctx canceled by the deferred cancel in handleTask) which is
	// harmless — the processes are already gone, kill() is a no-op.
	killDone := make(chan struct{})
	defer func() { close(killDone); killer.kill() }()
	go func() {
		select {
		case <-ctx.Done():
			killer.kill()
		case <-killDone:
		}
	}()
```

Rationale for BOTH the goroutine (on `ctx.Done()`) and the deferred `killer.kill()`:
- The goroutine kills promptly the moment cancel happens (don't wait for the reader loop to unwind).
- The deferred kill is the belt-and-suspenders sweep on every return path (normal done, failed, panic) so no tree ever leaks. `kill()` is idempotent.

- [ ] **Step 2: Confirm task.RunID is available for the log line**

`task backend.Task` is a param of `Execute`; `task.RunID` is a string field (used elsewhere in runner.go as `t.RunID.String()` → backend Task carries `RunID string`). Verify the field name; if the backend Task RunID field differs, use the correct one or drop the id from the log.

- [ ] **Step 3: Build**

Run: `cd backend && go build ./...`
Expected: clean. Also cross-check unix compiles: `GOOS=linux go build ./internal/daemon/...`

- [ ] **Step 4: Commit**

```bash
git add internal/daemon/backend/claude/claude.go
git commit -m "fix(daemon): kill agent process tree on cancel, not just claude.exe (workdir-lock leak)"
```

---

## Task 4: Regression test — grandchild dies on cancel

**Files:**
- Create: `internal/daemon/backend/claude/proctree_test.go`

This test does NOT need the real claude CLI. It verifies the killer kills a process tree: spawn a shell that spawns a long-sleeping grandchild, capture the grandchild pid, cancel, assert the grandchild is gone. Cross-platform: use a tiny Go helper as both parent and grandchild, OR use platform shells. Simplest portable approach: spawn `go run` is too heavy; instead spawn the OS sleep with a nested child.

- [ ] **Step 1: Write the test (portable via a spawned child that forks a grandchild)**

```go
//go:build windows

package claude

import (
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestProcessKiller_KillsGrandchild verifies the Job-Object killer reaps the
// whole tree, not just the direct child. The direct child (cmd.exe) spawns a
// long-lived grandchild (ping -t = sleep loop); after kill() the grandchild
// must be gone. Without the job, exec's default kill would leave it orphaned.
func TestProcessKiller_KillsGrandchild(t *testing.T) {
	// cmd.exe /c start /b spawns ping as a detached grandchild, then the parent
	// exits — but the grandchild is in our job, so kill() must still reap it.
	cmd := exec.Command("cmd.exe", "/c", "ping -n 30 127.0.0.1 > NUL")
	configureProcAttr(cmd)
	require.NoError(t, cmd.Start())

	killer := newProcessKiller()
	require.NoError(t, killer.assign(cmd))

	// Give the child a moment to spawn ping.
	time.Sleep(300 * time.Millisecond)

	// Find the ping grandchild.
	pingRunning := func() bool {
		out, _ := exec.Command("tasklist", "/FI", "IMAGENAME eq PING.EXE").CombinedOutput()
		return len(out) > 0 && containsFold(string(out), "PING.EXE")
	}
	require.True(t, pingRunning(), "ping grandchild should be running before kill")

	killer.kill()
	require.Eventually(t, func() bool { return !pingRunning() }, 3*time.Second, 100*time.Millisecond,
		"ping grandchild must be killed by the job-object teardown")
}

func containsFold(s, sub string) bool {
	return len(s) >= len(sub) && (indexFold(s, sub) >= 0)
}
func indexFold(s, sub string) int {
	// case-insensitive substring search (tasklist casing varies)
	ls, lsub := []rune(toLower(s)), []rune(toLower(sub))
	for i := 0; i+len(lsub) <= len(ls); i++ {
		ok := true
		for j := range lsub {
			if ls[i+j] != lsub[j] { ok = false; break }
		}
		if ok { return i }
	}
	return -1
}
func toLower(s string) string {
	b := []rune(s)
	for i, r := range b {
		if r >= 'A' && r <= 'Z' { b[i] = r + 32 }
	}
	return string(b)
}
```

NOTE: This is the Windows regression test (the platform where the bug bit). If `strings.Contains`/`strings.ToLower` are simpler, use them (import `strings`) instead of the hand-rolled helpers — the implementer should prefer the stdlib. Keep the test `//go:build windows`. A `//go:build !windows` sibling using `sh -c 'sleep 30 & ...'` + `pgrep` is OPTIONAL — add only if cheap; the bug and its verification are Windows-specific, so the Windows test is the required one.

- [ ] **Step 2: Run the test (it FAILS without the fix only if you temporarily neuter the job — skip that; just prove it PASSES with the fix)**

Run: `cd backend && go test -run TestProcessKiller_KillsGrandchild ./internal/daemon/backend/claude/ -count=1 -v`
Expected: PASS. (The test exercises the real killer; with the job object the grandchild dies.)

To prove the test is MEANINGFUL (would catch a regression): temporarily comment out the body of `windowsKiller.kill()` (or its `TerminateJobObject` line), re-run → it must FAIL (grandchild survives). Then restore. Paste both outputs.

- [ ] **Step 3: Commit**

```bash
git add internal/daemon/backend/claude/proctree_test.go
git commit -m "test(daemon): regression — agent grandchild process dies on cancel"
```

---

## Task 5: Verify + manual repro of the original symptom

- [ ] **Step 1: Full daemon package build + tests**

Run:
```bash
cd backend && go build ./... && go test ./internal/daemon/... -count=1
```
Expected: all pass (daemon package tests are mostly non-integration; the claude_cli-tagged ones are skipped without the tag). Paste output.

- [ ] **Step 2: Rebuild the daemon binary (committed in-tree / used by the desktop app)**

Run: `cd backend && go build -o daemon.exe ./cmd/daemon`
Expected: builds. The desktop app spawns this `daemon.exe`.

- [ ] **Step 3: Manual repro (the original bug)**

With the stack running (backend + frontend2 + Electron with the rebuilt daemon.exe):
1. Dispatch a run on a card that spawns a long-running tool (the AI-video card is ideal).
2. While it's running (mid tool call), cancel the run in the UI.
3. Dispatch a NEW run on the SAME card.
4. EXPECTED (fixed): the new run starts (no "workdir busy"); `tasklist` shows no orphan `claude.exe`/tool process for that workdir. BEFORE the fix this failed with "workdir busy".

Document the result.

---

## Self-Review checklist

- **Root cause addressed, not symptom:** the fix kills the orphaned tree (cause), rather than just deleting stale lock files or extending the retry window (symptoms). ✅
- **Cross-platform:** `_unix.go` (process group) + `_windows.go` (Job Object), matching the existing workdir lock split. ✅
- **Idempotent kill:** `kill()` safe to call from both the ctx-cancel goroutine and the deferred sweep. ✅
- **No new deps:** `golang.org/x/sys` already present. ✅
- **Defense in depth:** `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` reaps the tree even if explicit `TerminateJobObject` is missed (panic path). ✅
- **Belt-and-suspenders with existing lock release:** runner.go still releases the daemon's own lock; this fix additionally ensures the subprocess tree (the actual handle holder) is gone, so the lock is genuinely free. ✅
- **Meaningful regression test:** proven to fail when the kill is neutered. ✅
```
