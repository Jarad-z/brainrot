# Backend E2E Test Suite — Design

**Date:** 2026-05-17
**Scope:** End-to-end test cases that exercise the brainrot backend (HTTP API + browser WS + daemon WS + fake-backend daemon) as a real user would. Happy paths plus key failure/rejection branches. No service-layer stubbing.

## Goals

- Cover the full user-visible operation chain: auth → workspace → daemon install → agent → project → task → @mention → streamed reply.
- Cover RBAC enforcement, run lifecycle (cancel/fail), approval reject branch, daemon offline queueing, and WebSocket fanout ordering.
- Reuse the existing harness in `test/e2e/harness_test.go` and the fake-backend daemon pool.
- Each test isolates DB state (migrate up/down) and daemon workdir (`t.TempDir()`).

## Non-Goals

- Unit-level coverage of services/handlers (lives elsewhere).
- Exotic failure injection: mid-stream daemon disconnect, migration rollback, claude subprocess crash, partition-style concurrency.
- Performance / load testing.

## Test Infrastructure (shared)

- `Harness` (extend existing): in-process server + Postgres (port 5433) + daemon pool.
- Helpers to add:
  - `dialBrowserWS(t, session) *wsClient` with ordered `Expect(eventType, scope, id, timeout)` + drain-on-cleanup.
  - `seedWorkspaceWithRoles(t)` returning `{owner, editor, viewer}` sessions and ids.
  - `startDaemonForAgent(t, agentID, scriptName)` to attach a fake-backend script (reply / fail / request-approval / sleep-then-reply).
  - `waitRunStatus(t, runID, want, timeout)` polling helper.

## Test Cases

### A. Identity & Permissions

#### 1. Auth lifecycle
- Register user → login → `GET /me` 200 → logout → `GET /me` with old token → 401.
- Re-login should yield a new, distinct session token.

#### 2. RBAC role matrix
- Owner creates workspace, adds user-B (Editor) and user-C (Viewer).
- Viewer: `GET` workspace/projects/tasks/messages → 200; `POST` project, task, message, approval decide → 403.
- Editor: project/task/message/approval-decide → 200; `POST /workspaces/{id}/members`, `POST /workspaces/{id}/install-tokens` → 403.
- Owner: all of the above → 200.

### B. Daemon Lifecycle

#### 3. Daemon registration & heartbeat
- Owner issues install token.
- Daemon `POST /daemon/register` → returns `runtime_id` + `runtime_secret`.
- Re-using the same install token → 4xx (one-shot).
- Daemon heartbeats → `GET /workspaces/{id}/runtimes` shows `online=true`.
- Stop daemon, advance past heartbeat TTL → list shows `online=false`.

#### 4. Daemon offline → @mention queues, then drains on reconnect
- Agent bound to runtime R. R offline.
- Editor `@mention` agent in a task → response 200; run row exists with `status=pending`; message metadata flag indicates queued.
- Start daemon for R → it claims the pending run → run reaches `done`.
- Browser WS subscribed to task receives the late `run_*` events in order.

### C. @Mention Core Flow

#### 5. Happy path (baseline, mirrors existing `TestE2E_HappyPath`)
- Full chain: register → workspace → install token → daemon up → create agent → create project + task → `@mention` → assert `run` reaches `done` and an `agent` role message exists.
- Kept as the smoke baseline; other cases assume this works.

#### 6. Browser WebSocket event ordering & scope isolation
- Session-A subscribes `scope=task,id=T1`; same session also creates `T2` but does not subscribe to it.
- Session-B sends `@mention` in T1.
- Session-A must receive, in order: `message_added`(user) → `run_pending` → `run_running` → one or more `message_added`(agent) → `run_done`.
- Session-A must NOT receive any event for T2 (which Session-B also touches with a parallel `@mention`).
- Asserts ordering, no-loss, and subscription scoping.

#### 7. Concurrent @mention same task → queue + auto-promote
- Task T has an active run (long fake script).
- Same user `@mention`s same agent again → response 200; message persisted with `queued=true`; no second pending run yet (partial unique index holds).
- First run completes with `status=done` → server's `promoteQueued` picks up the queued message: a new run is enqueued (trigger_message_id = queued message), the message's `queued` flag is cleared, the daemon is woken, and the second run completes.
- Negative variant: if the first run completes with `failed` or `canceled`, the queued message is **not** promoted (current code: promotion only triggers on `done`). Add a second sub-case to lock this.

#### 8. Multi-agent mention in one message → cross-runtime
- One message `@mention`s agent-A (runtime R1) and agent-B (runtime R2).
- Two independent runs created, one per runtime; both daemons claim and reply; browser receives `message_added`(agent) from both, each tagged with its run id.

### D. Run Control & Failure

#### 9. Cancel run — all eligible states
The DB query `CancelActiveRunForCard` accepts `pending`, `claimed`, `running`, `awaiting_approval`. Test all four:
- **pending**: agent's daemon offline; `@mention` → run is pending; cancel → run = `canceled` immediately, no daemon involved.
- **claimed**: short race window; if hard to hit deterministically, drop this sub-case.
- **running**: standard case. `@mention` starts sleeping run; cancel → daemon receives `task_cancel` over WS → daemon reports `complete(status=canceled)` → run terminal = `canceled`; browser sees `run_canceled`. (Server already set status to `canceled` via the cancel query; the daemon's complete is essentially confirmation.)
- **awaiting_approval**: agent requests approval (run → `awaiting_approval`); cancel before user decides → run = `canceled`; subsequent `POST /approvals/{id}/decide` should be a no-op or error (approval is still pending in DB unless we also expire it — verify actual behavior and lock it).

#### 10. Run failure
- Fake backend script returns an error; daemon `POST /runs/{id}/complete` with `status=failed` and an error string.
- Run terminal = `failed`; error string surfaced via `GET /tasks/{id}/messages` (or run detail) metadata; browser receives `run_failed`.

### E. Approval Branch

#### 11. Approval denied (companion to existing `TestE2E_ApprovalApproved`)
Note on terminology: the API's `decision` field accepts `"approved"`, `"denied"`, `"approved_with_edits"` (see `internal/service/approval.go:143`). Use `"denied"`, not `"rejected"`.

Server-side semantics (from `Approval.Decide`): after a denied decision, server flips the run from `awaiting_approval` back to `running` and notifies the daemon via WS `approval_decided{decision:"denied", note}`. The run's final terminal state (`done` vs `failed`) is decided by the agent/daemon based on how the script handles the denial.

Test:
- Fake backend script: request approval → on `denied`, complete the run with `status=failed, error="user denied tool"`.
- Editor `POST /approvals/{id}/decide` with `{decision:"denied", note:"nope"}`.
- Assert approval row: `status=denied`, `decided_by_user_id` = editor, `decision_note="nope"`, `decided_at` non-null.
- Assert run transitions: `awaiting_approval` → `running` → `failed`; browser receives `approval_decided` then `run_failed` in order.
- Separately assert: a Viewer calling `POST /approvals/{id}/decide` → 403 (no state change).
- Optional sub-case: `approved_with_edits` with a modified tool input — daemon receives the modified payload; covers the third decision branch.

### F. Files & Artifacts

#### 12. Asset upload + run artifact roundtrip
- Editor `POST /projects/{id}/assets` uploads a small file → `GET /projects/{id}/assets` lists it; content can be fetched and matches.
- During a run, daemon `POST /runs/{id}/artifacts` uploads an artifact → after run completes, artifact is retrievable by an authorized member; `blob_key` points to the configured `localfs` store.

## Conventions

- Each test owns a fresh DB schema (migrate up at start, down at end) or runs against a per-test schema namespace if the harness supports it.
- WS assertions: bounded `select` with `time.After(2*time.Second)` per expected event; fail loudly with the buffered event log on miss/mismatch.
- Daemon scripts live under `test/e2e/scripts/` (or inline in helpers) with names like `reply_once.json`, `sleep_then_reply.json`, `request_approval.json`, `fail.json`.
- Tests must be runnable individually (`go test -tags=e2e -run TestE2E_RBACMatrix`) without ordering dependency.
- No `time.Sleep` for synchronization; use polling helpers with deadlines.

## Out of Scope (deferred)

- Daemon mid-run disconnect & reconnect; claim resumption semantics.
- Concurrent multi-daemon competing for the same run.
- Migration rollback safety.
- Claude CLI real-binary tests (already covered by `claude_cli` tagged tests).

## Resolved Contract Notes

Confirmed by reading source on 2026-05-17:
1. **Queued auto-promote** (`internal/service/run.go:95-119`): on `Run.Complete`, if `status == "done"`, `promoteQueued` picks the next queued message on the card and enqueues a new run; clears the `queued` flag. Failed/canceled runs do **not** trigger promotion.
2. **Cancel eligible states** (`pkg/db/queries/queue.sql:36-41`): `CancelActiveRunForCard` matches `status IN ('pending','claimed','running','awaiting_approval')`.
3. **Approval decision values & aftermath** (`internal/service/approval.go:141-214`): decision must be one of `approved` / `denied` / `approved_with_edits`. After decide, server sets run back to `running` and notifies the daemon; agent decides the final terminal state. Approval timeouts (`TimeoutExpired`) auto-fail the run with `error="approval_timeout"`.
