-- name: CreateRuntime :one
INSERT INTO agent_runtime (workspace_id, name, host, os, arch, secret_hash, capacity)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: GetRuntime :one
SELECT * FROM agent_runtime WHERE id = $1;

-- name: GetRuntimeWithSecret :one
SELECT id, workspace_id, secret_hash, revoked FROM agent_runtime WHERE id = $1;

-- name: ListRuntimesByWorkspace :many
SELECT * FROM agent_runtime
WHERE workspace_id = $1 AND revoked = false
ORDER BY created_at DESC;

-- name: UpdateRuntimeHeartbeat :exec
UPDATE agent_runtime
SET online = $2,
    last_heartbeat = now(),
    capacity = COALESCE(sqlc.narg('capacity')::int, capacity)
WHERE id = $1 AND revoked = false;

-- name: RevokeRuntime :exec
UPDATE agent_runtime SET revoked = true, online = false WHERE id = $1;

-- name: MarkRuntimesStale :many
-- Flips online=false on runtimes whose last heartbeat is older than 60s.
--
-- The IS NOT NULL guard exists because the WS-connect handler (SetRuntimeOnline)
-- can flip online=true before the daemon's first heartbeat lands. Without the
-- guard, the next sweeper tick (every 100ms in tests, 1s in prod) would see
-- online=true + last_heartbeat=NULL and immediately mark the runtime offline,
-- which then causes SweepStaleRuns to fail any in-flight run as
-- "runtime_offline" — exactly the symptom that broke TestE2E_RunFailure.
--
-- INVARIANT: agent_runtime.last_heartbeat is never reset to NULL after the
-- runtime's first heartbeat. The column starts NULL on CreateRuntime and is
-- only ever set forward by UpdateRuntimeHeartbeat. If a future migration
-- breaks this invariant, this sweeper will silently leave the affected
-- runtimes stuck online=true.
UPDATE agent_runtime SET online = false
WHERE online = true
  AND last_heartbeat IS NOT NULL
  AND last_heartbeat < now() - INTERVAL '60 seconds'
RETURNING id, workspace_id;

-- name: SetRuntimeOnline :exec
UPDATE agent_runtime SET online = $2 WHERE id = $1 AND revoked = false;
