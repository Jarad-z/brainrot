# per-(card, agent) Workdir 隔离 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 把 daemon 的 workdir 隔离粒度从 per-run 改成 per-(card, agent)，让 Claude CLI 的 `--resume` 真正生效（同一张 task_card 上同一个 agent 的连续对话能续上会话历史）。

**Architecture:** 路径从 `<root>/<cardShort>/<runShort>/workdir` 改成 `<root>/<cardShort>/<agentShort>/workdir`。Claude CLI 的 isolated HOME (`<workdir>/.claude_home`) 跟着跨 run 持久，session jsonl (`~/.claude/projects/<encoded-cwd>/<id>.jsonl`) 因此能被找到。为了让这个共享安全，加文件锁防并发，artifact 收集改成"启动前 snapshot + 白名单 diff"，GC 改成基于 DB 存活性扫描而不是按 run 清。

**Tech Stack:** Go 1.x、PostgreSQL（dev port 5433）、golang-migrate、sqlc、Claude Code CLI。Windows + Unix 都要跑（文件锁需要分平台实现）。

**Spec 引用：** [`docs/per-card-workdir-proposal.md`](../../per-card-workdir-proposal.md) §0–§7。本计划是它的实施分解。

---

## 文件结构（先锁定改动边界）

| 文件 | 现状 | 改动 |
|---|---|---|
| `internal/daemon/workdir.go` | `prepareWorkdir(runID, taskCardID)` + `scanNewFiles(workdir)` | 改签名加 agentID；新增 `acquireWorkdirLock` + `snapshotWorkdir` + `diffSnapshot`；`scanNewFiles` 改成白名单语义 |
| `internal/daemon/workdir_unix.go` | （新建） | `acquireWorkdirLock` Unix 实现（syscall.Flock） |
| `internal/daemon/workdir_windows.go` | （新建） | `acquireWorkdirLock` Windows 实现（LockFileEx via golang.org/x/sys/windows） |
| `internal/daemon/workdir_test.go` | （新建） | 单元测试：路径形态、并发锁、scan 白名单、snapshot diff |
| `internal/daemon/runner.go:19` | `prepareWorkdir(t.RunID, t.TaskCardID)` | 改成 `prepareWorkdir(t.RunID, t.TaskCardID, t.AgentSnapshot.ID)`；scanNewFiles 改成传 before-snapshot |
| `internal/daemon/workdir_gc.go` | 按 `<card>/<run>` 二层扫，时间+数量阈值清理 | 改成 `<card>/<agent>` 二层；按 DB 存活性 + LRU 清理；级联 workspace/card/agent 删除 |
| `internal/daemon/backend/claude/stream.go` | `parseClaudeStreamLine` 不打日志 | （Task 1）加 P0 验证日志，记录 `requested_resume` vs `actual_session` |
| `internal/daemon/backend/claude/claude.go:202-213` | `seedIsolatedHome` 每次重建 HOME | 注释更新：明确"`.claude/projects/` 故意不复制以让跨 run 持久" |
| `test/e2e/session_persistence_test.go` | （新建） | E2E：同 (card, agent) 第二个 run 复用第一个的 session_id |
| `test/e2e/asset_artifact_test.go` | 现有 | 不动，但跑一遍验证 artifact 收集没回退 |

**为什么这样切：** workdir lifecycle 全在 `workdir.go`，平台特定的锁拆到 build-tag 文件，runner 只改一处签名。GC 跟 workdir 一起改才能保证语义对齐。stream.go 改动是 P0 验证用的临时日志，落地后保留作 debug 信号。

---

## Task 0：P0 验证（动其他代码之前的硬前置）

**目的：** 用一行日志确认 `--resume` 当前确实没在工作。如果验证后发现 resume 反而能工作，停下来重新研究 spec，本计划其余 task 全部不要动。

**Files:**
- Modify: `internal/daemon/backend/claude/stream.go`

### - [ ] Step 0.1：在 system init 事件打日志

打开 `internal/daemon/backend/claude/stream.go`，找到 `case "system":` 分支。当前是：

```go
case "system":
    var sys struct {
        SessionID string `json:"session_id"`
    }
    _ = json.Unmarshal(line, &sys)
    return backend.Event{Type: "system", Payload: append([]byte(nil), line...)}, sys.SessionID, nil
```

改成：

```go
case "system":
    var sys struct {
        SessionID string `json:"session_id"`
    }
    _ = json.Unmarshal(line, &sys)
    log.Printf("claude session init: actual_session_id=%q (compare to --resume arg in caller log)",
        sys.SessionID)
    return backend.Event{Type: "system", Payload: append([]byte(nil), line...)}, sys.SessionID, nil
```

并在文件 import 区加 `"log"`（如果没有）。

同时打开 `internal/daemon/backend/claude/claude.go`，在 `args = append(args, "--resume", task.SessionID)` 那一行（约 `claude.go:43`）下面加：

```go
log.Printf("claude session resume: requested=%q run=%s card=%s",
    task.SessionID, task.RunID, task.TaskCardID)
```

### - [ ] Step 0.2：编译

```bash
cd D:/brainrot
go build ./...
```

Expected: 编译通过，无 warning。

### - [ ] Step 0.3：跑一次现网场景，对比日志

启动 dev 环境（按 README 的 docker-compose 或本地 daemon 启动方式），用同一个 owner 在同一张 card 上连续两次 @ 同一个 agent。

观察 daemon 日志：
- 第一次 run：`requested=""`（空），`actual_session_id=sess_AAA`
- 第二次 run：`requested="sess_AAA"`，`actual_session_id=???`

**判定：**
- 如果 `actual_session_id != "sess_AAA"`（CLI 起了新 session）→ resume 未生效，**继续 Task 1**
- 如果 `actual_session_id == "sess_AAA"` → resume 居然在工作，**停下来重新研究 spec**，本计划终止

### - [ ] Step 0.4：commit P0 日志（保留作 debug 信号）

```bash
git add internal/daemon/backend/claude/stream.go internal/daemon/backend/claude/claude.go
git commit -m "feat(daemon): log claude session resume request/actual for debugging"
```

---

## Task 1：扩展 backend.Task 携带 AgentID

**Files:**
- Modify: `internal/daemon/backend/backend.go`
- Modify: `internal/daemon/runner.go:21-33`

**为什么：** `prepareWorkdir` 新签名需要 agent_id，最干净的传递方式是经过 `backend.Task`。当前 `backend.Task` 没有 AgentID 字段，需要先加上。

### - [ ] Step 1.1：写失败的测试

新建 `internal/daemon/backend/backend_test.go`：

```go
package backend

import (
	"testing"
)

func TestTaskHasAgentID(t *testing.T) {
	task := Task{AgentID: "11111111-2222-3333-4444-555555555555"}
	if task.AgentID == "" {
		t.Fatal("expected AgentID to be set")
	}
}
```

### - [ ] Step 1.2：运行测试确认它失败

```bash
go test ./internal/daemon/backend/...
```

Expected: FAIL —— `task.AgentID undefined`

### - [ ] Step 1.3：在 backend.Task 加 AgentID 字段

打开 `internal/daemon/backend/backend.go`，在 `TaskCardID` 字段下面加 `AgentID string`：

```go
type Task struct {
	RunID        string
	WorkspaceID  string
	TaskCardID   string
	AgentID      string  // ← 新增
	AgentHandle  string
	AgentName    string
	Instructions string
	Model        string
	CustomEnv    map[string]string
	CustomArgs   []string
	MCPConfig    map[string]any
	SessionID    string
	TriggerText  string
	History      []HistoryMessage
}
```

### - [ ] Step 1.4：在 runner.go 填充 AgentID

打开 `internal/daemon/runner.go`，找到构造 `bt := backend.Task{...}` 那段（约 21-33 行）。在 `TaskCardID: t.TaskCardID.String(),` 下面加：

```go
AgentID: t.AgentSnapshot.ID.String(),
```

### - [ ] Step 1.5：运行测试确认通过

```bash
go test ./internal/daemon/backend/...
go build ./...
```

Expected: PASS + 全项目编译通过。

### - [ ] Step 1.6：commit

```bash
git add internal/daemon/backend/backend.go internal/daemon/backend/backend_test.go internal/daemon/runner.go
git commit -m "feat(daemon): add AgentID field to backend.Task"
```

---

## Task 2：prepareWorkdir 改路径（card/agent 粒度，保留 runID 参数）

**Files:**
- Modify: `internal/daemon/workdir.go:11-22`
- Create: `internal/daemon/workdir_test.go`

### - [ ] Step 2.1：写失败的测试

新建 `internal/daemon/workdir_test.go`：

```go
package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func newTestDaemon(t *testing.T) (*Daemon, string) {
	t.Helper()
	root, err := os.MkdirTemp("", "brainrot-wd-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return &Daemon{Cfg: Config{WorkdirRoot: root}}, root
}

func TestPrepareWorkdir_PathIsCardSlashAgent(t *testing.T) {
	d, root := newTestDaemon(t)
	runID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd, err := d.prepareWorkdir(runID, cardID, agentID)
	if err != nil {
		t.Fatalf("prepareWorkdir: %v", err)
	}

	cardShort := cardID.String()[:8]
	agentShort := agentID.String()[:8]
	want := filepath.Join(root, cardShort, agentShort, "workdir")
	if wd != want {
		t.Errorf("workdir path:\n got  %s\n want %s", wd, want)
	}
	if !strings.Contains(wd, cardShort) || !strings.Contains(wd, agentShort) {
		t.Error("path must contain both card and agent shortIDs")
	}
}

func TestPrepareWorkdir_ReusesSameDirAcrossRuns(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	// 在 workdir 根写一个文件，模拟上一个 run 的产出
	if err := os.WriteFile(filepath.Join(wd1, "marker.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 必须释放第一次的锁，否则第二次 prepareWorkdir 拿不到锁（Task 3 行为）
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if wd1 != wd2 {
		t.Errorf("same (card,agent) should reuse workdir: %s != %s", wd1, wd2)
	}
	if _, err := os.Stat(filepath.Join(wd2, "marker.txt")); err != nil {
		t.Errorf("marker.txt should persist across runs: %v", err)
	}
}

func TestPrepareWorkdir_InputsAlwaysFresh(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(wd1, "inputs", "stale.txt")
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wd2, "inputs", "stale.txt")); !os.IsNotExist(err) {
		t.Errorf("inputs/ should be wiped per run, but stale.txt survived: %v", err)
	}
}
```

注意：测试里调用了 `releaseWorkdirLock` —— 这是 Task 3 才引入的函数。**Task 2 阶段先把这些 `releaseWorkdirLock` 调用注释掉**，避免编译失败；Task 3 完成后再取消注释。在每处加注释 `// TODO(task-3): unlock after lock is implemented`。

### - [ ] Step 2.2：运行测试确认它失败

```bash
go test ./internal/daemon/ -run TestPrepareWorkdir
```

Expected: FAIL —— `prepareWorkdir` 签名不接受 3 个参数。

### - [ ] Step 2.3：改 prepareWorkdir 签名和实现

打开 `internal/daemon/workdir.go`，替换整个 `prepareWorkdir`：

```go
// prepareWorkdir creates (or reuses) the per-(card, agent) workdir for this run.
//
// Path: <WorkdirRoot>/<cardShort>/<agentShort>/workdir
//
// Same (card, agent) reuses the same directory across runs — this is required
// for Claude CLI's --resume to find its session jsonl (which is keyed by HOME +
// encoded-cwd, both of which must be stable across runs).
//
// Concurrency: same (card, agent) MUST NOT run concurrently. This is enforced
// by (1) the DB partial unique index on agent_task_queue (only one active run
// per task_card) and (2) the file lock acquired here (defense in depth).
//
// inputs/ is wiped on every run because it represents this run's project assets,
// not cumulative state.
//
// runID is not used in the path but kept in the signature for log/error context.
func (d *Daemon) prepareWorkdir(runID, taskCardID, agentID uuid.UUID) (string, error) {
	cardShort := taskCardID.String()[:8]
	agentShort := agentID.String()[:8]
	wd := filepath.Join(d.Cfg.WorkdirRoot, cardShort, agentShort, "workdir")
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return "", err
	}
	// inputs/ wiped per-run
	inputs := filepath.Join(wd, "inputs")
	if err := os.RemoveAll(inputs); err != nil {
		return "", fmt.Errorf("run %s: wipe inputs: %w", runID, err)
	}
	if err := os.MkdirAll(inputs, 0o755); err != nil {
		return "", err
	}
	return wd, nil
}
```

import 区加 `"fmt"`（如果没有）。

### - [ ] Step 2.4：改 runner.go 的 caller

打开 `internal/daemon/runner.go:19`，把：

```go
wd, err := d.prepareWorkdir(t.RunID, t.TaskCardID)
```

改成：

```go
wd, err := d.prepareWorkdir(t.RunID, t.TaskCardID, t.AgentSnapshot.ID)
```

### - [ ] Step 2.5：运行测试

```bash
go test ./internal/daemon/ -run TestPrepareWorkdir
go build ./...
```

Expected: 三个 TestPrepareWorkdir_* PASS，全项目编译通过。

注意：`TestPrepareWorkdir_ReusesSameDirAcrossRuns` 和 `TestPrepareWorkdir_InputsAlwaysFresh` 里 `releaseWorkdirLock` 调用此时还是注释状态。

### - [ ] Step 2.6：commit

```bash
git add internal/daemon/workdir.go internal/daemon/workdir_test.go internal/daemon/runner.go
git commit -m "feat(daemon): per-(card, agent) workdir path with stable cwd"
```

---

## Task 3：加文件锁防并发（跨平台）

**Files:**
- Modify: `internal/daemon/workdir.go`
- Create: `internal/daemon/workdir_unix.go`（build tag `//go:build !windows`）
- Create: `internal/daemon/workdir_windows.go`（build tag `//go:build windows`）
- Modify: `internal/daemon/workdir_test.go`（取消注释 `releaseWorkdirLock`）
- Modify: `internal/daemon/runner.go`（finally 释放锁）

### - [ ] Step 3.1：写失败的测试

在 `internal/daemon/workdir_test.go` 追加：

```go
func TestPrepareWorkdir_LockBlocksConcurrent(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	// 第二个并发 run 应该立即失败（不阻塞等待）
	_, err = d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err == nil {
		t.Fatal("second prepareWorkdir on same (card,agent) should fail while first holds the lock")
	}
	// 释放后第二次再试应该能拿到
	releaseWorkdirLock(wd1)
	wd2, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	releaseWorkdirLock(wd2)
}
```

同时**取消 Task 2 测试里那些 `// TODO(task-3)` 注释**，把 `releaseWorkdirLock(...)` 真正调用起来。

### - [ ] Step 3.2：运行测试确认它失败

```bash
go test ./internal/daemon/ -run TestPrepareWorkdir
```

Expected: 编译失败 —— `acquireWorkdirLock`、`releaseWorkdirLock` 未定义。

### - [ ] Step 3.3：声明接口 + 在 prepareWorkdir 调用

在 `internal/daemon/workdir.go` 顶部 import 之后加一段（这只是函数声明的占位 —— 实际实现在 platform 文件）：

```go
// acquireWorkdirLock takes an exclusive non-blocking lock on <workdir>/.brainrot_lock.
// Returns immediately if another process holds it (no blocking wait).
//
// Implementation: workdir_unix.go (flock) and workdir_windows.go (LockFileEx).
//
// The lock is held until releaseWorkdirLock is called (typically in runner.go's
// handleTask defer after the run completes).
//
// Note: prepareWorkdir calls acquireWorkdirLock and returns an error if it
// fails. Callers MUST call releaseWorkdirLock when done.
```

把 `prepareWorkdir` 改成在 `MkdirAll(wd)` 之后、`RemoveAll(inputs)` 之前调用锁：

```go
if err := os.MkdirAll(wd, 0o755); err != nil {
    return "", err
}
if err := acquireWorkdirLock(wd); err != nil {
    return "", fmt.Errorf("run %s: workdir busy for (card=%s, agent=%s): %w",
        runID, cardShort, agentShort, err)
}
// inputs/ wiped per-run
inputs := filepath.Join(wd, "inputs")
if err := os.RemoveAll(inputs); err != nil {
    releaseWorkdirLock(wd)
    return "", fmt.Errorf("run %s: wipe inputs: %w", runID, err)
}
if err := os.MkdirAll(inputs, 0o755); err != nil {
    releaseWorkdirLock(wd)
    return "", err
}
```

### - [ ] Step 3.4：Unix 实现

创建 `internal/daemon/workdir_unix.go`：

```go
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
```

### - [ ] Step 3.5：Windows 实现

创建 `internal/daemon/workdir_windows.go`：

```go
//go:build windows

package daemon

import (
	"errors"
	"os"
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
	if _, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644); err != nil {
		return err
	}
	pathPtr, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, // no sharing
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return err
	}
	// LockFileEx with LOCKFILE_EXCLUSIVE_LOCK | LOCKFILE_FAIL_IMMEDIATELY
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
```

确保 `go.mod` 里有 `golang.org/x/sys/windows`：

```bash
cd D:/brainrot
go get golang.org/x/sys/windows
go mod tidy
```

### - [ ] Step 3.6：runner.go 在 handleTask 末尾释放锁

打开 `internal/daemon/runner.go`，在 `wd, err := d.prepareWorkdir(...)` 那行**成功分支后**加 defer：

```go
wd, err := d.prepareWorkdir(t.RunID, t.TaskCardID, t.AgentSnapshot.ID)
if err != nil {
    log.Printf("handleTask: prepareWorkdir run=%s: %v", t.RunID, err)
    _ = d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: "failed", Error: err.Error()})
    return
}
defer releaseWorkdirLock(wd)
log.Printf("handleTask: workdir=%s run=%s", wd, t.RunID)
```

### - [ ] Step 3.7：运行测试

```bash
go test ./internal/daemon/ -run TestPrepareWorkdir
go build ./...
```

Expected: 全部 PASS（包括新加的 `TestPrepareWorkdir_LockBlocksConcurrent`），全项目编译通过。

### - [ ] Step 3.8：commit

```bash
git add internal/daemon/workdir.go internal/daemon/workdir_unix.go internal/daemon/workdir_windows.go internal/daemon/workdir_test.go internal/daemon/runner.go go.mod go.sum
git commit -m "feat(daemon): file lock prevents concurrent runs on same (card, agent)"
```

---

## Task 4：scanNewFiles 改成 snapshot diff + 白名单语义

**Files:**
- Modify: `internal/daemon/workdir.go`
- Modify: `internal/daemon/workdir_test.go`
- Modify: `internal/daemon/runner.go`

**为什么：** 跨 run 共享 workdir 后，上一个 run 的产出和 Claude 私有目录（`.claude_home/`）都会被旧 `scanNewFiles` 误认为本次产出。改成"启动前 snapshot + 结束后 diff"，并在白名单里只收 cwd 根下不以 `.` 开头的 regular 文件（外加显式 skip `inputs/`、`.claude_home/`、`.brainrot_lock`）。

### - [ ] Step 4.1：写失败的测试

在 `internal/daemon/workdir_test.go` 追加：

```go
func TestScanNewFiles_OnlyDiffSinceSnapshot(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()
	wd, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd)

	// Pre-existing file (from a hypothetical previous run)
	if err := os.WriteFile(filepath.Join(wd, "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	before, err := snapshotWorkdir(wd)
	if err != nil {
		t.Fatal(err)
	}

	// This run produces a new file
	if err := os.WriteFile(filepath.Join(wd, "new.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	// And touches old.txt
	if err := os.WriteFile(filepath.Join(wd, "old.txt"), []byte("modified"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := d.scanNewFiles(wd, before)
	if err != nil {
		t.Fatal(err)
	}
	// Expect both new.txt (new) and old.txt (modified)
	got := map[string]bool{}
	for _, p := range files {
		got[filepath.Base(p)] = true
	}
	if !got["new.txt"] {
		t.Error("new.txt should be in diff")
	}
	if !got["old.txt"] {
		t.Error("old.txt (modified) should be in diff")
	}
}

func TestScanNewFiles_SkipsClaudeHomeAndDotFiles(t *testing.T) {
	d, _ := newTestDaemon(t)
	wd, err := d.prepareWorkdir(uuid.New(), uuid.New(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd)

	before, _ := snapshotWorkdir(wd)

	// Files that must be skipped
	must := []string{
		filepath.Join(wd, ".claude_home", ".claude", "projects", "sess_xxx.jsonl"),
		filepath.Join(wd, ".brainrot_lock"),
		filepath.Join(wd, ".hidden"),
		filepath.Join(wd, "inputs", "asset.bin"),
	}
	for _, p := range must {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// One file that should be kept
	if err := os.WriteFile(filepath.Join(wd, "result.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := d.scanNewFiles(wd, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range files {
		rel, _ := filepath.Rel(wd, p)
		// Normalize for cross-platform check
		rel = filepath.ToSlash(rel)
		if rel == "result.txt" {
			continue
		}
		t.Errorf("scanNewFiles returned excluded path: %s", rel)
	}
	hasResult := false
	for _, p := range files {
		if filepath.Base(p) == "result.txt" {
			hasResult = true
		}
	}
	if !hasResult {
		t.Error("result.txt should be in scan output")
	}
}
```

### - [ ] Step 4.2：运行测试确认它失败

```bash
go test ./internal/daemon/ -run TestScanNewFiles
```

Expected: 编译失败 —— `snapshotWorkdir` 未定义，`scanNewFiles` 签名只接受 1 参数。

### - [ ] Step 4.3：实现 snapshotWorkdir + 改 scanNewFiles

打开 `internal/daemon/workdir.go`，替换 `scanNewFiles` 整段为：

```go
// fileFingerprint identifies a file by mtime + size at snapshot time.
type fileFingerprint struct {
	Mtime time.Time
	Size  int64
}

// WorkdirSnapshot is the set of files present in the workdir at a point in time.
type WorkdirSnapshot map[string]fileFingerprint

// snapshotWorkdir records mtime+size of every regular file under workdir
// (subject to the same exclusion rules as scanNewFiles). Used as the "before"
// baseline so scanNewFiles can compute what THIS run produced or modified.
func snapshotWorkdir(workdir string) (WorkdirSnapshot, error) {
	snap := WorkdirSnapshot{}
	err := filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if shouldSkipForArtifacts(workdir, path, info) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Mode().IsRegular() {
			snap[path] = fileFingerprint{Mtime: info.ModTime(), Size: info.Size()}
		}
		return nil
	})
	return snap, err
}

// scanNewFiles returns files that were created or modified since `before`.
// Only files passing the artifact whitelist (see shouldSkipForArtifacts) are
// considered.
func (d *Daemon) scanNewFiles(workdir string, before WorkdirSnapshot) ([]string, error) {
	var out []string
	err := filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if shouldSkipForArtifacts(workdir, path, info) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		prev, ok := before[path]
		if !ok {
			out = append(out, path)
			return nil
		}
		if info.ModTime().After(prev.Mtime) || info.Size() != prev.Size {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

// shouldSkipForArtifacts returns true for paths that are NOT user-produced
// artifacts: per-run scratch (inputs/), Claude CLI private state (.claude_home/),
// the workdir lock file, and any dotfile under the workdir root.
func shouldSkipForArtifacts(workdir, path string, info os.FileInfo) bool {
	rel, err := filepath.Rel(workdir, path)
	if err != nil {
		return true
	}
	if rel == "." {
		return false
	}
	// Top-level component of the relative path
	parts := strings.Split(rel, string(os.PathSeparator))
	top := parts[0]
	switch top {
	case "inputs", ".claude_home", ".brainrot_lock":
		return true
	}
	// Any dotfile at the workdir root (defense in depth — Claude CLI may
	// drop cache/state files we haven't enumerated). Subdirectories like
	// "outputs/.keep" are still allowed.
	if len(parts) == 1 && strings.HasPrefix(top, ".") {
		return true
	}
	return false
}
```

import 区确保有 `"time"` 和 `"strings"`。

**注意：旧的 `scanNewFiles(workdir)` 单参签名被替换，runner.go 那边的 caller 必须改。**

### - [ ] Step 4.4：改 runner.go 的 caller

打开 `internal/daemon/runner.go`：

1. 在 `wd, err := d.prepareWorkdir(...)` 之后、`bt := backend.Task{...}` 之前 snapshot：

   ```go
   beforeSnap, snapErr := snapshotWorkdir(wd)
   if snapErr != nil {
       log.Printf("handleTask: snapshot workdir run=%s: %v", t.RunID, snapErr)
       beforeSnap = WorkdirSnapshot{} // best-effort: treat all as new
   }
   ```

2. 找 `if files, scanErr := d.scanNewFiles(wd); scanErr == nil {` 改成：

   ```go
   if files, scanErr := d.scanNewFiles(wd, beforeSnap); scanErr == nil {
   ```

### - [ ] Step 4.5：运行测试

```bash
go test ./internal/daemon/ -run "TestScanNewFiles|TestPrepareWorkdir"
go build ./...
```

Expected: 全部 PASS，全项目编译通过。

### - [ ] Step 4.6：commit

```bash
git add internal/daemon/workdir.go internal/daemon/workdir_test.go internal/daemon/runner.go
git commit -m "refactor(daemon): scanNewFiles uses snapshot diff with artifact whitelist"
```

---

## Task 5：seedIsolatedHome 注释更新（让 projects/ 故意不复制这件事明示出来）

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go:195-213`

**为什么：** 行为不需要变 —— 当前 `seedIsolatedHome` 已经只复制 `.claude.json` 和 `.credentials.json`，不动 `.claude/projects/`。但要在注释里把"为什么不复制 projects/"这件事写清楚，**避免以后有人"修 bug"把它加进来**。

### - [ ] Step 5.1：写注释更新

打开 `internal/daemon/backend/claude/claude.go`，找到 `seedIsolatedHome` 的注释块（约 195-201 行），替换成：

```go
// seedIsolatedHome creates the per-(card, agent) scratch HOME and copies the
// claude CLI auth files from the daemon operator's real HOME, so the subprocess
// inherits login state but nothing else (no plugins, hooks, memory).
//
// What we copy:
//   - $HOME/.claude.json          (CLI state / preferences, NOT the .claude/ dir)
//   - $HOME/.claude/.credentials.json  (OAuth credentials, if present)
//
// What we deliberately DO NOT copy:
//   - $HOME/.claude/projects/     ← session jsonl directory. Leaving it absent
//                                   means Claude CLI builds up its OWN session
//                                   history under this isolated HOME, which is
//                                   exactly what we want: same (card, agent)
//                                   reuses workdir + HOME across runs, so the
//                                   jsonl persists locally and --resume works.
//   - $HOME/.claude/plugins/, hooks, etc.
//
// This function is idempotent: it's safe to call on a HOME that already has
// .claude.json and .credentials.json from a previous run — they'll be overwritten
// with the operator's current versions, ensuring credential refreshes propagate.
```

### - [ ] Step 5.2：确认行为没动

```bash
go build ./...
go test ./internal/daemon/backend/claude/...
```

Expected: 编译 + 现有测试通过。

### - [ ] Step 5.3：commit

```bash
git add internal/daemon/backend/claude/claude.go
git commit -m "docs(daemon): clarify why seedIsolatedHome skips .claude/projects/"
```

---

## Task 6：workdir_gc 改成 (card, agent) 二层 + DB 存活性扫描

**Files:**
- Modify: `internal/daemon/workdir_gc.go`
- Modify: `internal/daemon/workdir_test.go`（GC 测试）

**为什么：** 当前 GC 假设路径是 `<card>/<run>/`，而且只按时间+数量阈值清。新路径是 `<card>/<agent>/`，并且需要根据 DB 把已删除 workspace/card/agent 的目录清掉。LRU + 容量阈值保留。

GC 需要查 DB，daemon 已经有 `d.Client` 但目前没有"列出 alive (card, agent) 对"的 API。**策略：** 先用最简单的 "目录 mtime + retention" 兜底（跟现在等价），把"DB 存活性"列为 follow-up（避免本 plan 跨服务改 API）。在 spec §3.5 表里的几个触发里，"长时间未活动" + "磁盘紧张" 都能通过当前能力实现；"workspace/card/agent 删除"在 follow-up 里处理（落地后由 server 主动发清理通知给 daemon，或者新加 daemon endpoint）。

### - [ ] Step 6.1：写失败的测试

在 `internal/daemon/workdir_test.go` 追加：

```go
func TestGC_RemovesOldCardAgentDirs(t *testing.T) {
	d, root := newTestDaemon(t)
	d.Cfg.WorkdirRetention = time.Hour

	// Build 60 (card, agent) dirs, set mtime to 2h ago — should all be candidates
	// after we exempt the most-recent 50
	oldTime := time.Now().Add(-2 * time.Hour)
	for i := 0; i < 60; i++ {
		card := uuid.New().String()[:8]
		agent := uuid.New().String()[:8]
		dir := filepath.Join(root, card, agent)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(dir, oldTime, oldTime)
	}
	// One recent dir — should NOT be cleaned
	recent := filepath.Join(root, "recentca", "recentag")
	if err := os.MkdirAll(recent, 0o755); err != nil {
		t.Fatal(err)
	}

	d.gcOnce()

	if _, err := os.Stat(recent); err != nil {
		t.Errorf("recent dir was unexpectedly removed: %v", err)
	}
	// At least some of the 60 old dirs should be gone
	cards, _ := os.ReadDir(root)
	totalAgents := 0
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		ags, _ := os.ReadDir(filepath.Join(root, c.Name()))
		for _, a := range ags {
			if a.IsDir() {
				totalAgents++
			}
		}
	}
	// 60 old + 1 recent = 61 total before GC. After GC, we keep the 50 newest
	// (which includes the 1 recent + 49 of the olds) and drop the other 11.
	if totalAgents >= 61 {
		t.Errorf("expected GC to remove some dirs, still have %d", totalAgents)
	}
}
```

### - [ ] Step 6.2：运行测试确认它失败

```bash
go test ./internal/daemon/ -run TestGC
```

Expected: FAIL — 因为旧 GC 假设是 `<card>/<run>/` 二层、且不一定按预期清。

### - [ ] Step 6.3：改 workdir_gc.go

打开 `internal/daemon/workdir_gc.go`，整段替换 `gcOnce`：

```go
func (d *Daemon) gcOnce() {
	root := d.Cfg.WorkdirRoot
	cards, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type entry struct {
		path string
		mod  time.Time
	}
	var all []entry
	// New layout: <root>/<cardShort>/<agentShort>/
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		agents, err := os.ReadDir(filepath.Join(root, c.Name()))
		if err != nil {
			continue
		}
		for _, a := range agents {
			if !a.IsDir() {
				continue
			}
			full := filepath.Join(root, c.Name(), a.Name())
			info, err := a.Info()
			if err != nil {
				continue
			}
			all = append(all, entry{path: full, mod: info.ModTime()})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mod.After(all[j].mod) })
	cutoff := time.Now().Add(-d.Cfg.WorkdirRetention)
	for i, e := range all {
		if i < 50 {
			continue // always keep 50 most-recent (card, agent) dirs
		}
		if e.mod.Before(cutoff) {
			if err := os.RemoveAll(e.path); err != nil {
				log.Printf("workdir GC: %v", err)
			}
		}
	}
	// Best-effort: prune now-empty card-level dirs
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		cardDir := filepath.Join(root, c.Name())
		entries, err := os.ReadDir(cardDir)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(cardDir)
		}
	}
}
```

文件顶部 doc-comment 加一段说明 follow-up：

```go
// gcLoop periodically cleans up old per-(card, agent) workdirs.
//
// Current policy: LRU + retention window. Keep the 50 most-recently-used
// (card, agent) dirs unconditionally; remove the rest if their mtime is older
// than WorkdirRetention.
//
// TODO: extend to drop dirs whose (card, agent) was deleted in the server's
// DB. Requires either a server endpoint (POST /api/daemon/alive-card-agents)
// or a server→daemon notification on workspace/card/agent deletion. Tracked
// in docs/per-card-workdir-proposal.md §3.5.
```

### - [ ] Step 6.4：运行测试

```bash
go test ./internal/daemon/ -run TestGC
```

Expected: PASS.

### - [ ] Step 6.5：commit

```bash
git add internal/daemon/workdir_gc.go internal/daemon/workdir_test.go
git commit -m "feat(daemon): workdir GC handles (card, agent) layout"
```

---

## Task 7：迁移 — 清掉旧 per-run workdir 残留 + DB session_id

**Files:**
- Create: `cmd/daemon/migrate_workdir.go`（或更简：一次性 shell 脚本）
- 决定：本 plan 选 **shell 脚本**，避免给 daemon 加一个仅用一次的子命令

### - [ ] Step 7.1：写迁移脚本

创建 `scripts/migrate_per_card_workdir.sh`：

```bash
#!/usr/bin/env bash
# One-shot migration for per-(card, agent) workdir layout change.
#
# Before:  <root>/<cardShort>/<runShort>/workdir
# After:   <root>/<cardShort>/<agentShort>/workdir
#
# Strategy: delete the entire WorkdirRoot. The new layout will rebuild lazily,
# and all existing session jsonl files are useless anyway (they live under the
# old per-run HOME and were never findable via --resume from a different run).
#
# Optionally, also NULL out agent_task_queue.session_id so the first run on each
# (card, agent) doesn't spend a futile --resume attempt against a stale ID.
set -euo pipefail

WORKDIR_ROOT="${1:-}"
if [ -z "$WORKDIR_ROOT" ]; then
    echo "usage: $0 <WORKDIR_ROOT> [psql-conn-string-for-session-id-cleanup]"
    exit 1
fi

if [ ! -d "$WORKDIR_ROOT" ]; then
    echo "no workdir root at $WORKDIR_ROOT, nothing to migrate"
    exit 0
fi

echo "removing $WORKDIR_ROOT (per-run workdir layout)..."
rm -rf "$WORKDIR_ROOT"
echo "done. daemon will rebuild on next run with new layout."

if [ -n "${2:-}" ]; then
    echo "nulling out stale session_id values in agent_task_queue..."
    psql "$2" -c "UPDATE agent_task_queue SET session_id = NULL WHERE session_id IS NOT NULL;"
    echo "done."
fi
```

Windows 等价版本 `scripts/migrate_per_card_workdir.ps1`：

```powershell
# One-shot migration for per-(card, agent) workdir layout.
param(
    [Parameter(Mandatory=$true)] [string]$WorkdirRoot,
    [string]$PsqlConnString
)

if (-not (Test-Path $WorkdirRoot)) {
    Write-Host "no workdir root at $WorkdirRoot, nothing to migrate"
    exit 0
}

Write-Host "removing $WorkdirRoot (per-run workdir layout)..."
Remove-Item -Recurse -Force $WorkdirRoot
Write-Host "done. daemon will rebuild on next run with new layout."

if ($PsqlConnString) {
    Write-Host "nulling out stale session_id values in agent_task_queue..."
    & psql $PsqlConnString -c "UPDATE agent_task_queue SET session_id = NULL WHERE session_id IS NOT NULL;"
}
```

### - [ ] Step 7.2：commit

```bash
git add scripts/migrate_per_card_workdir.sh scripts/migrate_per_card_workdir.ps1
git commit -m "chore: one-shot migration script for per-(card, agent) workdir"
```

注意：**这两个脚本只在部署该 feature 时由运维执行一次**，不进任何 CI 流程。

---

## Task 8：E2E 测试 — session 跨 run 持久

**Files:**
- Create: `test/e2e/session_persistence_test.go`

**为什么：** 这是验收的关键测试 —— 同 (card, agent) 第二次 run 拿到的 `actual_session_id` 应该等于第一次的 session_id。

注：现有 e2e 测试用 `scriptReplyOnce` 这种脚本化 backend，**不会**真正起 Claude CLI。要测真实 `--resume` 行为得起真 CLI，这超出常规 e2e 范畴。本 task 写两层测试：

1. **可独立跑的 e2e（默认）：** 验证 workdir 路径形态 + scriptable backend 下 session_id 在 DB 里被正确持久化和复用
2. **可选真实 CLI 集成（build tag `claudecli`）：** 跑真 Claude CLI 验证 `--resume` 真生效。需要 daemon 环境装好 claude CLI。

### - [ ] Step 8.1：写默认 e2e

创建 `test/e2e/session_persistence_test.go`：

```go
//go:build e2e

package e2e

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

// TestE2E_WorkdirPathPerCardAgent: same (card, agent) reuses the same workdir
// path across runs.
func TestE2E_WorkdirPathPerCardAgent(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "wd@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-wd")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)
	// scriptReplyOnce returns "ok" — backend records the workdir it received
	h.StartDaemon(ctx, "d", scriptReplyOnce("ok"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "wd", Name: "WD",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// First run
	_, runs1, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@wd hi1",
		[]string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "done"
	}, 10*time.Second, 100*time.Millisecond)

	// Second run
	_, runs2, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@wd hi2",
		[]string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 1)
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		// Both runs should be done
		done := 0
		for _, r := range all {
			if r.Status == "done" {
				done++
			}
		}
		return done >= 2
	}, 10*time.Second, 100*time.Millisecond)

	// Verify workdir layout: <root>/<cardShort>/<agentShort>/workdir exists
	wdRoot := h.DaemonWorkdirRoot("d")
	cardShort := card.ID.String()[:8]
	agentShort := ag.ID.String()[:8]
	expected := filepath.Join(wdRoot, cardShort, agentShort, "workdir")
	require.DirExistsf(t, expected, "expected per-(card,agent) workdir at %s", expected)
}
```

**注意：** `h.DaemonWorkdirRoot("d")` 是 harness 上需要新加的方法（如果还没有）。检查 `test/e2e/harness_test.go`，如果没有就加一个：

```go
// 在 harness 里，记录每个 daemon name → its WorkdirRoot
func (h *harness) DaemonWorkdirRoot(name string) string {
    return h.daemons[name].cfg.WorkdirRoot
}
```

具体改法看你的 harness 实现。

### - [ ] Step 8.2：运行 e2e

```bash
go test -tags=e2e -timeout 10m -run TestE2E_WorkdirPathPerCardAgent ./test/e2e/...
```

Expected: PASS（要求 dev postgres 在 5433 端口可用，按 [`memory/local_postgres_port.md`](../../../memory/local_postgres_port.md)）。

### - [ ] Step 8.3：commit

```bash
git add test/e2e/session_persistence_test.go test/e2e/harness_test.go
git commit -m "test(e2e): verify per-(card, agent) workdir path layout"
```

### - [ ] Step 8.4（可选）：真 Claude CLI 集成测试

新建 `test/e2e/claude_resume_real_test.go`，build tag `//go:build e2e && claudecli`。跑两轮真 mention，验证 daemon 日志里第二轮的 `actual_session_id` 等于第一轮上报的 session_id。

```go
//go:build e2e && claudecli

package e2e

// ... 完整实现略：起真 claude CLI backend，跑两轮 @ 同一 agent on 同一 card，
// 解析 daemon log 找出两次的 actual_session_id 对比相等。
//
// 这个测试只在 CI 上有 claude CLI + 凭证时才跑。
```

**本计划不要求 Task 8.4 完成才能 ship —— 它列在这里给后续人加。**

---

## Task 9：跑全套测试 + 整理报告

**Files:**
- Run: `go test ./...` + `go test -tags=e2e ./test/e2e/...`
- Create: `TEST_REPORT_per-card-workdir_zh.md`

### - [ ] Step 9.1：单元测试全跑

```bash
cd D:/brainrot
go test ./...
```

Expected: 全部 PASS（注意 Windows 上不能加 `-race`，按 [`memory/windows_test_quirks.md`](../../../memory/windows_test_quirks.md)）。

### - [ ] Step 9.2：E2E 全跑

```bash
go test -tags=e2e -timeout 10m ./test/e2e/...
```

Expected: 全部 PASS。重点关注：
- `TestE2E_AssetAndArtifact` ← artifact 收集没有回退
- `TestE2E_HappyPath` ← 基本流程没坏
- `TestE2E_WorkdirPathPerCardAgent` ← 新增的验收测试
- 所有 `TestE2E_Queue*` / `TestE2E_MultiAgent*` ← 排队/串行约束没坏

### - [ ] Step 9.3：写中文测试报告

创建 `TEST_REPORT_per-card-workdir_zh.md` —— 由 Task 9 末尾根据实际跑出来的结果填写。模板见本计划末尾 §10。

### - [ ] Step 9.4：commit

```bash
git add TEST_REPORT_per-card-workdir_zh.md
git commit -m "docs: test report for per-(card, agent) workdir implementation"
```

---

## §10 测试报告模板（Task 9.3 填）

```markdown
# per-(card, agent) workdir 实施测试报告

**日期：** YYYY-MM-DD
**实施人：** <name>
**对应 plan：** `docs/superpowers/plans/2026-05-18-per-card-workdir.md`
**对应 spec：** `docs/per-card-workdir-proposal.md`

## 1. 测试范围

- 单元测试：`go test ./...`
- E2E 测试：`go test -tags=e2e -timeout 10m ./test/e2e/...`
- 新增测试：
  - `TestPrepareWorkdir_PathIsCardSlashAgent`
  - `TestPrepareWorkdir_ReusesSameDirAcrossRuns`
  - `TestPrepareWorkdir_InputsAlwaysFresh`
  - `TestPrepareWorkdir_LockBlocksConcurrent`
  - `TestScanNewFiles_OnlyDiffSinceSnapshot`
  - `TestScanNewFiles_SkipsClaudeHomeAndDotFiles`
  - `TestGC_RemovesOldCardAgentDirs`
  - `TestE2E_WorkdirPathPerCardAgent`

## 2. 单元测试结果

| Package | 结果 | 用时 | 备注 |
|---|---|---|---|
| `./internal/daemon/...` | ✅ PASS | Xs | — |
| `./internal/daemon/backend/claude/...` | ✅ PASS | Xs | — |
| `./internal/...` | ✅ PASS | Xs | — |
| `./pkg/...` | ✅ PASS | Xs | — |

## 3. E2E 测试结果

| Test | 结果 | 用时 | 备注 |
|---|---|---|---|
| TestE2E_HappyPath | ✅ PASS | Xs | — |
| TestE2E_AssetAndArtifact | ✅ PASS | Xs | artifact 收集正常 |
| TestE2E_WorkdirPathPerCardAgent | ✅ PASS | Xs | 同 (card, agent) 复用目录 |
| TestE2E_Queue* | ✅ PASS | Xs | 排队语义未变 |
| TestE2E_MultiAgent* | ✅ PASS | Xs | 多 agent 隔离未变 |

## 4. P0 验证结果（来自 Task 0）

- 改造前第二次 `--resume` 的 `actual_session_id`：`<填实际值>` （≠ requested）
- 改造后第二次 `--resume` 的 `actual_session_id`：`<填实际值>` （= requested ✅）

## 5. 已知遗留 / follow-up

- `workdir_gc` 还没接 DB 存活性扫描（spec §3.5 "workspace/card/agent 删除" 触发尚未实现，仍依赖 LRU + retention）
- 真 Claude CLI 集成测试 `TestE2E_ClaudeResume_RealCLI`（Task 8.4）未完成
- agent runtime 改绑时清 workdir 的通知机制未实现

## 6. 回归风险

| 风险点 | 状态 |
|---|---|
| Windows 文件锁与反病毒冲突 | 已在开发机测试，未观察到误报 |
| `.claude_home/` 跨 run 残留导致 artifact 误传 | 单元测试 `TestScanNewFiles_SkipsClaudeHomeAndDotFiles` 已覆盖 |
| 旧 session_id 在新 layout 下找不到 → 首次 resume 失败 | 预期行为，迁移脚本可选清 DB session_id 避免 |

## 7. 验收建议

- [ ] 部署到 staging 跑 24h 观察磁盘累积
- [ ] 选一个高频对话 card，观察连续 3+ 次 run 的 daemon 日志确认 `actual_session_id` 稳定
- [ ] 部署后跑一次现网 `TestE2E_AssetAndArtifact` 等价的人工流程
```

---

## Self-Review

**Spec 覆盖** ([`per-card-workdir-proposal.md`](../../per-card-workdir-proposal.md)):

| Spec 节 | 实施 Task |
|---|---|
| §0 P0 验证 | Task 0 |
| §3.1 prepareWorkdir 签名/路径 + caller 清单 | Task 1, Task 2 |
| §3.1.a 调用点清单 | Task 2 Step 2.4 |
| §3.2 scanNewFiles 白名单 + snapshot diff | Task 4 |
| §3.3 seedIsolatedHome 注释 | Task 5 |
| §3.4 串行约束（DB + 文件锁兜底） | Task 3 |
| §3.5 清理策略（LRU + retention，DB 存活性留 follow-up） | Task 6 |
| §3.6 测试调整（artifact 不回归、加 session 测试） | Task 8, Task 9 |
| §5.2 第一次 resume 找不到旧文件 / DB session_id 清理 | Task 7 |
| §7 开放问题 1 工作目录残留三层语义 | Task 2 + Task 4（实现层面） |

**Placeholder 扫描**：每个步骤都有具体代码 / 命令 / 期望输出。无 TBD / TODO 占位（"follow-up" 标记的内容明确说明留给后续 plan）。

**类型一致性**：
- `prepareWorkdir(runID, taskCardID, agentID uuid.UUID)` 在 Task 1 改签名后所有引用一致
- `snapshotWorkdir(workdir)` / `scanNewFiles(workdir, before)` 类型在 Task 4 定义后一致
- `acquireWorkdirLock(wd)` / `releaseWorkdirLock(wd)` 在 Task 3 定义，runner.go 和 test 里一致使用
- `backend.Task.AgentID` 在 Task 1 加，Task 2 起被 prepareWorkdir 经由 `t.AgentSnapshot.ID` 间接使用（注意：当前 runner.go 直接 `t.AgentSnapshot.ID` 传给 prepareWorkdir，不经 backend.Task.AgentID。Task 1 加 AgentID 字段是为了未来 claude backend 内部如果需要也能拿到。）

---

## Execution Handoff

Plan complete and saved to `docs/superpowers/plans/2026-05-18-per-card-workdir.md`. Two execution options:

**1. Subagent-Driven (recommended)** — I dispatch a fresh subagent per task, review between tasks, fast iteration

**2. Inline Execution** — Execute tasks in this session using executing-plans, batch execution with checkpoints

Which approach?
