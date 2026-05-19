# Prompt Redundancy Optimization Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Eliminate redundant prompt content (history re-transmission) now that `per-card-workdir` is landed and `--resume` should actually work — OR delete the `--resume` dead-code path if validation shows it still doesn't work.

**Architecture:** This plan is **branching**. Phase 0 runs a one-shot experiment to determine whether `--resume` is actually resuming session state under the new per-(card, agent) workdir layout. Phase 1 (Path A: trim history) executes only if Phase 0 confirms `--resume` works. Phase 2 (Path B: delete dead code) executes only if Phase 0 confirms it still doesn't work. Phase 3 documents the result either way. Do not run Phase 1 and Phase 2 — pick one.

**Tech Stack:** Go 1.25.3, Postgres 17 (port 5433), sqlc, golang-migrate, `claude` CLI subprocess on Windows + Unix, WebSocket daemon↔server protocol.

**Reference docs:**
- [`docs/prompt-redundancy-tradeoffs.md`](../../prompt-redundancy-tradeoffs.md) — full background
- [`docs/three-proposals-revision-spec.md`](../../three-proposals-revision-spec.md) — overall sequencing
- [`docs/per-card-workdir-proposal.md`](../../per-card-workdir-proposal.md) — already implemented, this plan builds on it

**Pre-conditions (confirmed by user, 2026-05-19):**
- `per-card-workdir` is merged. `prepareWorkdir(ctx, runID, taskCardID, agentID)` exists at `internal/daemon/runner.go:19`, returns a stable path scoped to (card, agent). Workdir lock helpers (`releaseWorkdirLock`) exist.
- P0 verification log is already wired at `internal/daemon/backend/claude/claude.go:115-119` — `loggedResume` prints `requested_resume`, `actual_session`, `match` once per run.

---

## File Structure

Files this plan will touch:

| File | Responsibility | Path A | Path B |
|---|---|:---:|:---:|
| `internal/daemon/backend/claude/claude.go` | Build prompt + spawn CLI | modify `buildPrompt` (strip history) | strip `--resume` arg, drop `sessionID` field + `SessionID()` method |
| `internal/daemon/backend/claude/claude_test.go` | Unit tests for prompt + CLI | add tests for history-stripped prompt | drop session-related tests |
| `internal/daemon/runner.go` | Per-run orchestration | unchanged | drop SessionID capture + `Complete` field |
| `pkg/protocol/tasks.go` | Wire DTO | unchanged | drop `ClaimedTask.SessionID`, `CompleteReq.SessionID` |
| `internal/service/message.go` | Enqueue + resume lookup | unchanged | drop `resumeSession` func + its call sites |
| `pkg/db/queries/queue.sql` | SQL queries | unchanged | drop `session_id` from `EnqueueTask`, `FinishRun` |
| `pkg/db/generated/queue.sql.go` (regen) | sqlc output | unchanged | regenerated |
| `migrations/000007_drop_session_id.{up,down}.sql` | Drop the column | unchanged | new pair |
| `test/e2e/*` | E2E coverage | new `TestE2E_HistoryNotRetransmitted` | new `TestE2E_HistoryRetransmittedWorks` |
| `docs/prompt-redundancy-tradeoffs.md` | Decision log | append decision row | append decision row |

---

## Phase 0: Validate the assumption (one run, ~10 minutes)

The decision log at `claude.go:115-119` is already in place. We need actual log output to decide between Path A and Path B.

### Task 0.1: Capture baseline log output from two consecutive runs

**Files:**
- Read: `internal/daemon/backend/claude/claude.go:104-123`
- No code changes in this task — this is a measurement, not an edit

- [ ] **Step 1: Start the dev DB and server**

```bash
./scripts/db-up.sh
go run ./cmd/server &
SERVER_PID=$!
```

- [ ] **Step 2: Start a daemon (assumes one is registered)**

```bash
go run ./cmd/daemon 2>&1 | tee /tmp/daemon-phase0.log &
DAEMON_PID=$!
```

If no daemon is registered, run the register flow first per `CLAUDE.md`.

- [ ] **Step 3: Trigger two consecutive `@agent` mentions on the same card**

Through the web UI, on one task card, mention the same agent twice in a row. Wait for the first run to finish (status=done) before sending the second message.

- [ ] **Step 4: Inspect the log for both runs**

```bash
grep "claude session:" /tmp/daemon-phase0.log
```

Expected output is two lines, one per run. The **second** line is the one that matters:

- `match=true` and `requested_resume == actual_session` → `--resume` works. **Go to Phase 1 (Path A).**
- `match=false` (typically `requested_resume="sess_xxx"` and `actual_session="sess_yyy"`, different) → `--resume` still doesn't work. **Go to Phase 2 (Path B).**
- `requested_resume=""` on the second run → the server isn't passing SessionID. Investigate `resumeSession` in `internal/service/message.go:170-185` before deciding.

- [ ] **Step 5: Record the result**

Append a row to the decision log at the bottom of `docs/prompt-redundancy-tradeoffs.md` §6:

```markdown
| 2026-05-19 | Phase 0 实测：requested_resume=<x> actual_session=<y> match=<bool> → 走 Path <A|B> | <作者> | claude.go:115-119 一次 mention 实测日志 |
```

- [ ] **Step 6: Stop server and daemon**

```bash
kill $DAEMON_PID $SERVER_PID
```

- [ ] **Step 7: Commit the decision log update**

```bash
git add docs/prompt-redundancy-tradeoffs.md
git commit -m "docs: record phase 0 resume validation result"
```

---

## Path A — `--resume` works: trim history from prompt

**Skip this entire section if Phase 0 returned `match=false`.**

Hypothesis: with `per-card-workdir` keeping HOME + cwd stable, `--resume` rehydrates the conversation from local jsonl. The `# Recent history` block in `buildPrompt` is now redundant: the CLI already knows it. Instructions stay (per docs §1.3 they aren't restored by resume).

### Task A.1: Write the failing test for history-free prompt

**Files:**
- Modify: `internal/daemon/backend/claude/claude_test.go`

- [ ] **Step 1: Read the existing test file to find the prompt test**

```bash
grep -n "buildPrompt\|TestBuildPrompt" internal/daemon/backend/claude/claude_test.go
```

- [ ] **Step 2: Add a new failing test asserting history is NOT included when SessionID is set**

Append to `internal/daemon/backend/claude/claude_test.go`:

```go
func TestBuildPrompt_OmitsHistoryWhenResuming(t *testing.T) {
	task := backend.Task{
		SessionID:    "sess_abc",
		Instructions: "be helpful",
		History: []backend.HistoryMessage{
			{Role: "user", Content: "earlier turn"},
		},
		TriggerText: "new request",
	}
	got := buildPrompt(task)
	if strings.Contains(got, "Recent history") {
		t.Fatalf("history block must be omitted when SessionID is set; got:\n%s", got)
	}
	if strings.Contains(got, "earlier turn") {
		t.Fatalf("history content must not appear when SessionID is set; got:\n%s", got)
	}
	if !strings.Contains(got, "be helpful") {
		t.Fatalf("instructions must still appear; got:\n%s", got)
	}
	if !strings.Contains(got, "new request") {
		t.Fatalf("trigger text must still appear; got:\n%s", got)
	}
}

func TestBuildPrompt_IncludesHistoryWhenFreshSession(t *testing.T) {
	task := backend.Task{
		SessionID: "",
		History: []backend.HistoryMessage{
			{Role: "user", Content: "first message"},
		},
		TriggerText: "now",
	}
	got := buildPrompt(task)
	if !strings.Contains(got, "Recent history") {
		t.Fatalf("history block must appear when no SessionID; got:\n%s", got)
	}
	if !strings.Contains(got, "first message") {
		t.Fatalf("history content must appear when no SessionID; got:\n%s", got)
	}
}
```

Add `"strings"` to the import block if it isn't already imported.

- [ ] **Step 3: Run the test, confirm it fails**

```bash
go test -run TestBuildPrompt_OmitsHistoryWhenResuming ./internal/daemon/backend/claude/...
```

Expected: FAIL — `buildPrompt` currently always includes history.

- [ ] **Step 4: Commit the failing test**

```bash
git add internal/daemon/backend/claude/claude_test.go
git commit -m "test: assert history omitted when resuming session"
```

### Task A.2: Implement the prompt change

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go:178-192` (`buildPrompt`)

- [ ] **Step 1: Edit `buildPrompt` to gate history on SessionID**

Replace the function body:

```go
func buildPrompt(task backend.Task) string {
	out := ""
	if task.Instructions != "" {
		out += "# System instructions\n" + task.Instructions + "\n\n"
	}
	// History is only included for fresh sessions. When resuming
	// (SessionID != ""), the Claude CLI rehydrates the conversation from
	// local jsonl, so re-sending history would duplicate every prior turn
	// in context.
	if task.SessionID == "" && len(task.History) > 0 {
		out += "# Recent history\n"
		for _, h := range task.History {
			out += "[" + h.Role + "] " + h.Content + "\n"
		}
		out += "\n"
	}
	out += "# Current request\n" + task.TriggerText + "\n"
	return out
}
```

- [ ] **Step 2: Run the new tests, confirm they pass**

```bash
go test -run TestBuildPrompt ./internal/daemon/backend/claude/...
```

Expected: PASS (both new tests + any existing `TestBuildPrompt_*`).

- [ ] **Step 3: Run the full claude backend unit suite**

```bash
go test -short ./internal/daemon/backend/claude/...
```

Expected: PASS.

- [ ] **Step 4: Run the full short unit suite**

```bash
go test -short ./...
```

Expected: PASS.

- [ ] **Step 5: Run code-reviewer agent per project convention (CLAUDE.md)**

Address any CRITICAL/HIGH findings before committing.

- [ ] **Step 6: Commit**

```bash
git add internal/daemon/backend/claude/claude.go
git commit -m "feat: skip history in prompt when --resume is active"
```

### Task A.3: E2E test — agent stays coherent across runs without history retransmission

**Files:**
- Create: `test/e2e/prompt_redundancy_test.go`

- [ ] **Step 1: Locate existing e2e patterns**

```bash
ls test/e2e/
grep -rn "build e2e" test/e2e/ | head -5
```

Look at one existing e2e test in `test/e2e/` for the harness pattern (server boot, daemon claim, mention flow).

- [ ] **Step 2: Write the e2e test**

Create `test/e2e/prompt_redundancy_test.go`:

```go
//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// TestE2E_HistoryNotRetransmitted verifies that after a successful first run,
// a follow-up mention on the same (card, agent) sends a prompt WITHOUT the
// # Recent history block (relying on --resume to rehydrate context).
func TestE2E_HistoryNotRetransmitted(t *testing.T) {
	env := setupE2E(t) // existing helper; adapt to actual setup signature
	defer env.Teardown()

	card := env.CreateCard(t)
	env.MentionAgent(t, card, "first request")
	env.WaitRunDone(t, card)

	captured := env.CaptureNextPromptStdin(t)
	env.MentionAgent(t, card, "second request")
	env.WaitRunDone(t, card)

	prompt := captured.Get()
	if strings.Contains(prompt, "Recent history") {
		t.Fatalf("second run prompt unexpectedly contains history block:\n%s", prompt)
	}
	if !strings.Contains(prompt, "second request") {
		t.Fatalf("second run prompt missing trigger text:\n%s", prompt)
	}
}
```

If `CaptureNextPromptStdin` / `MentionAgent` helpers don't exist, look at how other e2e tests intercept the claude CLI invocation (likely via a stub backend factory) and copy that pattern. **Do not invent helpers** — match what's in `test/e2e/`.

- [ ] **Step 3: Run the e2e test**

```bash
go test -tags=e2e -run TestE2E_HistoryNotRetransmitted ./test/e2e/...
```

Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add test/e2e/prompt_redundancy_test.go
git commit -m "test(e2e): assert history omitted on resumed runs"
```

### Task A.4: Document the decision

**Files:**
- Modify: `docs/prompt-redundancy-tradeoffs.md` §6 and §4.1

- [ ] **Step 1: Append to §6 decision record**

```markdown
| 2026-05-19 | Path A 落地：buildPrompt 在 SessionID != "" 时跳过 history 拼接。Phase 0 实测确认 --resume 已生效。 | <作者> | E2E TestE2E_HistoryNotRetransmitted 通过 |
```

- [ ] **Step 2: Update §4.1 follow-up table — mark "history 是否冗余" as ✅ confirmed redundant when resuming**

Update the existing row in the experiments table:

```markdown
| history 是否冗余 | buildPrompt 中按 SessionID 门控 history 拼接 | ✅ 2026-05-19 实测通过，已落地 |
```

- [ ] **Step 3: Commit**

```bash
git add docs/prompt-redundancy-tradeoffs.md
git commit -m "docs: record path A landed, history redundancy resolved"
```

### Task A.5: Final verification

- [ ] **Step 1: Run full test suite**

```bash
go test -short ./...
```

- [ ] **Step 2: If Docker is up, run integration tests**

```bash
go test -tags=integration ./...
```

- [ ] **Step 3: Run e2e**

```bash
go test -tags=e2e ./test/e2e/...
```

All must pass. **Path A complete — stop here. Do not run Path B.**

---

## Path B — `--resume` still broken: delete the dead code

**Skip this entire section if Phase 0 returned `match=true`.**

Hypothesis: even with `per-card-workdir` landed, `--resume` is not actually rehydrating context (e.g., Claude CLI behavior changed, or another mismatch remains). In that case the `--resume` machinery is silently failing optimization. Delete it; history retransmission via stdin is and remains the source of truth.

### Task B.1: Failing test asserting `--resume` is no longer passed

**Files:**
- Modify: `internal/daemon/backend/claude/claude_test.go`

- [ ] **Step 1: Add a failing test asserting Execute no longer constructs `--resume`**

Look at the existing args-construction test (likely `TestExecute_Args*` or a stub-based test). Append:

```go
func TestExecute_NoResumeFlag(t *testing.T) {
	captured := stubExec(t) // existing helper used by other tests in this file
	b, _ := New()
	_ = b.Execute(context.Background(), t.TempDir(), backend.Task{
		// SessionID intentionally non-empty to prove it is ignored:
		SessionID:   "sess_legacy",
		TriggerText: "x",
	}, func(backend.Event) {})
	for _, a := range captured.Args() {
		if a == "--resume" {
			t.Fatalf("--resume must no longer be passed; args=%v", captured.Args())
		}
	}
}
```

If `stubExec` doesn't exist by that name, find the test stub used by sibling tests in the same file and reuse its name.

- [ ] **Step 2: Run, confirm FAIL**

```bash
go test -run TestExecute_NoResumeFlag ./internal/daemon/backend/claude/...
```

Expected: FAIL.

- [ ] **Step 3: Commit failing test**

```bash
git add internal/daemon/backend/claude/claude_test.go
git commit -m "test: assert --resume no longer passed to claude CLI"
```

### Task B.2: Remove `--resume` from the CLI args

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go:43-45`

- [ ] **Step 1: Delete the `--resume` branch**

Remove these lines from `Execute`:

```go
if task.SessionID != "" {
    args = append(args, "--resume", task.SessionID)
}
```

- [ ] **Step 2: Run the new test, confirm PASS**

```bash
go test -run TestExecute_NoResumeFlag ./internal/daemon/backend/claude/...
```

- [ ] **Step 3: Run the full claude backend suite**

```bash
go test -short ./internal/daemon/backend/claude/...
```

Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/daemon/backend/claude/claude.go
git commit -m "refactor: stop passing --resume; resume never actually rehydrated"
```

### Task B.3: Remove `SessionID` capture from the backend

**Files:**
- Modify: `internal/daemon/backend/claude/claude.go:21-28, 114-123, 148-152`

- [ ] **Step 1: Delete `sessionID` field, `SessionID()` method, and the capture branch**

In `Backend` struct, remove the `sessionID string` field. Delete the `SessionID()` method entirely. In `Execute`'s scanner loop, remove the `c.sessionID = sess` write and the surrounding mutex acquisition (keep the log line — it's still useful for the next debugging session, but it now logs only).

After edit, the relevant block becomes:

```go
if sess != "" {
    if !loggedResume {
        log.Printf("claude session: requested_resume=%q actual_session=%q match=%v",
            task.SessionID, sess, task.SessionID != "" && task.SessionID == sess)
        loggedResume = true
    }
}
```

- [ ] **Step 2: Run claude backend tests**

```bash
go test -short ./internal/daemon/backend/claude/...
```

If existing tests reference `SessionID()`, delete those test functions — they're testing dead behavior.

Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add internal/daemon/backend/claude/
git commit -m "refactor: drop sessionID capture from claude backend"
```

### Task B.4: Remove SessionID from runner / Complete call

**Files:**
- Modify: `internal/daemon/runner.go:101-104`
- Modify: `pkg/protocol/tasks.go:13, 40-44`

- [ ] **Step 1: Drop `ClaimedTask.SessionID` and `CompleteReq.SessionID`**

In `pkg/protocol/tasks.go`:
- Delete line 13: `SessionID     string           json:"session_id,omitempty"`
- Delete from `CompleteReq` struct: `SessionID string json:"session_id,omitempty"` (line ~43)

- [ ] **Step 2: Drop SessionID propagation in runner.go**

In `internal/daemon/runner.go`:
- Remove `SessionID: t.SessionID,` from the `backend.Task` literal (line ~55)
- Delete the `sessionID := ""` block that probes `b.(interface{ SessionID() string })` (lines ~101-104)
- Wherever `Complete(...)` is called with `SessionID: sessionID`, remove the field

Also check `internal/daemon/backend/backend.go` (or wherever `backend.Task` is defined) — remove the `SessionID string` field from the struct if present.

- [ ] **Step 3: Run daemon unit tests**

```bash
go test -short ./internal/daemon/...
```

Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/daemon/ pkg/protocol/
git commit -m "refactor: drop SessionID from wire protocol and runner"
```

### Task B.5: Remove `resumeSession` from service layer

**Files:**
- Modify: `internal/service/message.go:170-185` (the `resumeSession` func)
- Modify: `internal/service/message.go` (call site around line 116)

- [ ] **Step 1: Delete `resumeSession` function**

Remove the entire `resumeSession` function (lines ~170-185).

- [ ] **Step 2: Update the call site in `EnqueueTask`**

Find the line that calls `resumeSession(ctx, qtx, cardID, v.id)` (around line 116). Either:
- Pass `pgtype.Text{}` directly (an empty/null value), OR
- If `EnqueueTaskParams.SessionID` is being dropped (Task B.6), remove the assignment entirely.

- [ ] **Step 3: Run service tests**

```bash
go test -short ./internal/service/...
```

If `internal/service/message_test.go` tests `resumeSession` directly, delete those tests.

Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/service/
git commit -m "refactor: remove resumeSession lookup"
```

### Task B.6: Drop `session_id` from SQL and regenerate sqlc

**Files:**
- Modify: `pkg/db/queries/queue.sql:3, 33`
- Regenerate: `pkg/db/generated/queue.sql.go`

- [ ] **Step 1: Edit `EnqueueTask` query**

In `pkg/db/queries/queue.sql`, change:

```sql
-- name: EnqueueTask :one
INSERT INTO agent_task_queue
  (workspace_id, task_card_id, agent_id, runtime_id, trigger_message_id, agent_snapshot, session_id)
VALUES ($1,$2,$3,$4,$5,$6,$7)
```

to:

```sql
-- name: EnqueueTask :one
INSERT INTO agent_task_queue
  (workspace_id, task_card_id, agent_id, runtime_id, trigger_message_id, agent_snapshot)
VALUES ($1,$2,$3,$4,$5,$6)
```

- [ ] **Step 2: Edit `FinishRun` query**

Change:

```sql
-- name: FinishRun :exec
UPDATE agent_task_queue
   SET status = $2, error = $3, finished_at = now(), session_id = COALESCE(sqlc.narg('session_id')::text, session_id)
 WHERE id = $1;
```

to:

```sql
-- name: FinishRun :exec
UPDATE agent_task_queue
   SET status = $2, error = $3, finished_at = now()
 WHERE id = $1;
```

- [ ] **Step 3: Regenerate sqlc**

```bash
sqlc generate -f sqlc.yaml
```

- [ ] **Step 4: Fix any callers that broke**

```bash
go build ./...
```

If build fails because callers reference `EnqueueTaskParams.SessionID` or `FinishRunParams.SessionID`, remove those field assignments.

- [ ] **Step 5: Run short tests**

```bash
go test -short ./...
```

Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add pkg/db/queries/queue.sql pkg/db/generated/ internal/
git commit -m "refactor: drop session_id from queue queries; regen sqlc"
```

### Task B.7: Drop the `session_id` column

**Files:**
- Create: `migrations/000007_drop_session_id.up.sql`
- Create: `migrations/000007_drop_session_id.down.sql`

- [ ] **Step 1: Verify the next migration number**

```bash
ls migrations/ | sort | tail -5
```

Confirm `000006_*` is the latest. If not, use the next number after the actual latest.

- [ ] **Step 2: Write the up migration**

Create `migrations/000007_drop_session_id.up.sql`:

```sql
ALTER TABLE agent_task_queue DROP COLUMN IF EXISTS session_id;
```

- [ ] **Step 3: Write the down migration**

Create `migrations/000007_drop_session_id.down.sql`:

```sql
ALTER TABLE agent_task_queue ADD COLUMN IF NOT EXISTS session_id text;
```

- [ ] **Step 4: Apply the migration locally**

```bash
./scripts/migrate.sh up
```

Verify with:

```bash
docker exec -it $(docker compose ps -q postgres) psql -U brainrot brainrot -c "\d agent_task_queue" | grep session_id
```

Expected: no output (column gone).

- [ ] **Step 5: Test the down migration**

```bash
./scripts/migrate.sh down 1
./scripts/migrate.sh up
```

Both must succeed.

- [ ] **Step 6: Run integration tests (Docker required)**

```bash
go test -tags=integration ./...
```

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add migrations/000007_drop_session_id.up.sql migrations/000007_drop_session_id.down.sql
git commit -m "feat(db): drop agent_task_queue.session_id"
```

### Task B.8: E2E test — history retransmission still keeps agent coherent

**Files:**
- Create: `test/e2e/prompt_redundancy_test.go`

- [ ] **Step 1: Write the e2e test**

```go
//go:build e2e

package e2e

import "testing"

// TestE2E_HistoryRetransmittedWorks confirms that without --resume, an agent
// still picks up prior turns via the # Recent history block in the prompt.
func TestE2E_HistoryRetransmittedWorks(t *testing.T) {
	env := setupE2E(t)
	defer env.Teardown()

	card := env.CreateCard(t)
	env.MentionAgent(t, card, "remember the number 42")
	env.WaitRunDone(t, card)

	resp := env.MentionAndCaptureResponse(t, card, "what number did I just tell you?")
	if !containsAny(resp, "42", "forty-two") {
		t.Fatalf("agent failed to recall prior turn via history retransmission; resp=%s", resp)
	}
}
```

Match the helper names actually present in `test/e2e/`. **Do not invent helpers** — find the closest existing pattern and copy it.

- [ ] **Step 2: Run e2e**

```bash
go test -tags=e2e -run TestE2E_HistoryRetransmittedWorks ./test/e2e/...
```

Expected: PASS.

- [ ] **Step 3: Commit**

```bash
git add test/e2e/prompt_redundancy_test.go
git commit -m "test(e2e): assert history retransmission keeps agent coherent"
```

### Task B.9: Document the decision

**Files:**
- Modify: `docs/prompt-redundancy-tradeoffs.md` §6, §1, §2

- [ ] **Step 1: Append the decision row in §6**

```markdown
| 2026-05-19 | Path B 落地：per-card-workdir 已合并但 --resume 仍未生效，删除 SessionID 相关死代码。History 重传保留为唯一上下文延续机制。 | <作者> | Phase 0 实测日志 match=false，TestE2E_HistoryRetransmittedWorks 通过 |
```

- [ ] **Step 2: Add a "Status: resolved (Path B)" banner near the top of the doc**

Replace the `**状态：** 待 P0 验证后决策` line with:

```markdown
**状态：** 已决策（2026-05-19，Path B：删除 --resume 死代码）
```

- [ ] **Step 3: Commit**

```bash
git add docs/prompt-redundancy-tradeoffs.md
git commit -m "docs: record path B landed, --resume dead code removed"
```

### Task B.10: Final verification

- [ ] **Step 1: Full suite**

```bash
go test -short ./...
go test -tags=integration ./...
go test -tags=e2e ./test/e2e/...
```

All must pass.

- [ ] **Step 2: Run code-reviewer agent per CLAUDE.md before any squash/PR**

Address CRITICAL/HIGH findings. **Path B complete.**

---

## Phase 3: Cross-link the docs (regardless of path)

### Task 3.1: Update the cross-references

**Files:**
- Modify: `docs/per-card-workdir-proposal.md` — add link to this plan's outcome
- Modify: `docs/three-proposals-revision-spec.md` §5 Phase 3 — mark complete

- [ ] **Step 1: Mark §5 Phase 3 done in three-proposals-revision-spec.md**

Add a checkbox / status mark next to Phase 3 entries:

```markdown
### Phase 3：prompt-redundancy（让 history 不重传）—— 已完成 2026-05-19（走 Path <A|B>）
```

- [ ] **Step 2: Add backlink from per-card-workdir-proposal.md**

Append to the proposal's TL;DR or §7 Open Questions:

```markdown
> **Resolved 2026-05-19:** per-card-workdir landed → prompt-redundancy Phase 0
> 实测结果：走 Path <A|B>，详见
> [`docs/superpowers/plans/2026-05-19-prompt-redundancy.md`](./superpowers/plans/2026-05-19-prompt-redundancy.md)
```

- [ ] **Step 3: Commit**

```bash
git add docs/per-card-workdir-proposal.md docs/three-proposals-revision-spec.md
git commit -m "docs: cross-link prompt-redundancy resolution"
```

---

## Self-Review Notes

- **Spec coverage:** plan addresses the three-proposals spec §5 Phase 3 (3.1, 3.2, 3.3, 3.4) and the prompt-redundancy doc §2 paths A/B/D. Path C ("自己镜像 jsonl") is explicitly out of scope per the source doc's "不推荐".
- **Branching is intentional:** Path A and Path B are mutually exclusive — Phase 0's measurement decides. The plan author must not execute both.
- **Test stub helpers (`stubExec`, `setupE2E`, `MentionAgent`, etc.)** are referenced by likely name; the executor **must** verify exact names against the codebase before writing the test code. Where names don't match, copy the nearest existing pattern in the same test file.
- **Migrations:** Path B introduces `000007_drop_session_id.*`. If another migration with that number landed first, bump.
- **Code-reviewer + full test gate before each commit** is mandated by `CLAUDE.md`. Each task above already includes a "run tests" step; the code-reviewer step is noted at the end of each major group.
