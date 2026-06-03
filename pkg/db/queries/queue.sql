-- name: EnqueueTask :one
INSERT INTO agent_task_queue
  (workspace_id, task_card_id, agent_id, runtime_id, trigger_message_id, agent_snapshot, session_id)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: ClaimPendingTasks :many
WITH picked AS (
  SELECT atq.id FROM agent_task_queue atq
   WHERE atq.runtime_id = $1 AND atq.status = 'pending'
   ORDER BY atq.created_at
   LIMIT $2
   FOR UPDATE SKIP LOCKED
)
UPDATE agent_task_queue q
   SET status = 'claimed', claimed_at = now()
  FROM picked
 WHERE q.id = picked.id
RETURNING q.*;

-- name: SetRunRunning :exec
UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1;

-- name: SetRunAwaitingApproval :exec
UPDATE agent_task_queue SET status = 'awaiting_approval' WHERE id = $1;

-- name: SetRunRunningFromApproval :exec
UPDATE agent_task_queue SET status = 'running' WHERE id = $1 AND status = 'awaiting_approval';

-- name: FinishRun :execrows
-- Conditional terminal write (CB-3): only finishes a run that is NOT already
-- terminal, closing the check-then-act race where a concurrent user cancel
-- (Task.CancelActiveRun, its own tx) commits between Run.Complete's GetRun read
-- and this write and would otherwise be clobbered back to 'done'/'failed'. The
-- predicate is the correctness barrier; the in-Go guard at run.go is now only a
-- fast-path. Reports rows affected so Run.Complete can bail (no promoteQueued /
-- RunCompleted event / auto-callback) on a no-op completion. The COALESCE on
-- session_id is unaffected.
UPDATE agent_task_queue
   SET status = $2, error = $3, finished_at = now(), session_id = COALESCE(sqlc.narg('session_id')::text, session_id)
 WHERE id = $1
   AND status NOT IN ('done','failed','canceled');

-- name: CancelActiveRunForCard :one
UPDATE agent_task_queue
   SET status = 'canceled', finished_at = now()
 WHERE task_card_id = $1
   AND status IN ('pending','claimed','running','awaiting_approval')
RETURNING id, runtime_id;

-- name: ClearQueuedMessagesForCard :exec
-- Strip the `queued` metadata flag from every user message on this card.
-- Used by CancelActiveRun to prevent zombie queued messages from being
-- resurrected by a future Run.Complete -> promoteQueued.
UPDATE message
   SET metadata = metadata - 'queued'
 WHERE task_card_id = $1
   AND role = 'user'
   AND (metadata->>'queued')::boolean = true;

-- name: GetRun :one
SELECT * FROM agent_task_queue WHERE id = $1;

-- name: GetRunForRuntime :one
-- Daemon write-path authorization: only returns the run if it was enqueued
-- against the calling runtime. Mirrors GetPluginVersionForRuntime. Binds the
-- URL-supplied run_id to the authenticated runtime so a runtime in workspace B
-- (or a read-only viewer-registered runtime) cannot forge messages / mark runs
-- done / upload artifacts / request approvals on a run it does not own. Returns
-- ErrNoRows on mismatch, which the service maps to a 404 (no run-id oracle).
SELECT * FROM agent_task_queue WHERE id = $1 AND runtime_id = $2;

-- name: ListRunsByCard :many
SELECT * FROM agent_task_queue WHERE task_card_id = $1 ORDER BY created_at DESC;

-- name: SweepStaleRuns :many
UPDATE agent_task_queue q
   SET status = 'failed', error = 'runtime_offline', finished_at = now()
  FROM agent_runtime r
 WHERE q.runtime_id = r.id
   AND r.online = false
   AND q.status IN ('claimed','running','awaiting_approval')
RETURNING q.id, q.task_card_id, q.workspace_id;

-- name: GetLatestTerminalRunForCard :one
SELECT * FROM agent_task_queue
 WHERE task_card_id = $1 AND status IN ('done','failed','canceled')
 ORDER BY finished_at DESC NULLS LAST
 LIMIT 1;
