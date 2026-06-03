-- name: CreateRuntime :one
INSERT INTO agent_runtime (workspace_id, user_id, name, host, os, arch, secret_hash, capacity)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING *;

-- name: GetActiveRuntimeForUser :one
-- Returns the (workspace, user)'s active runtime if it exists. Used by
-- Register() to decide between "create new row" vs "replace secret on existing".
SELECT * FROM agent_runtime
WHERE workspace_id = $1 AND user_id = $2 AND revoked = false;

-- name: ReplaceRuntimeSecret :one
-- When the same user re-registers from the same machine (lost credentials,
-- desktop reinstall, etc.), keep the existing runtime row so agents pinned to
-- it keep working — just rotate the secret and refresh host/os/arch.
UPDATE agent_runtime
SET secret_hash = $2,
    host = $3,
    os = $4,
    arch = $5,
    name = $6,
    online = false,
    last_heartbeat = NULL
WHERE id = $1
RETURNING *;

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

-- name: RevokeRuntime :execrows
-- Workspace-scoped revoke: the workspace_id predicate ensures a caller cannot
-- revoke a runtime that lives in a different workspace even if they pass a valid
-- runtime id. Returns rows affected so the service can distinguish "revoked" from
-- "no such runtime in this workspace" (zero rows).
UPDATE agent_runtime SET revoked = true, online = false
WHERE id = $1 AND workspace_id = $2;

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
-- INVARIANT: when agent_runtime.online is true, last_heartbeat is non-NULL.
-- The column starts NULL on CreateRuntime and is only ever set forward by
-- UpdateRuntimeHeartbeat. ReplaceRuntimeSecret resets it to NULL but also
-- forces online=false in the same statement, so this sweeper's WHERE clause
-- (online=true AND last_heartbeat IS NOT NULL) remains correct.
UPDATE agent_runtime SET online = false
WHERE online = true
  AND last_heartbeat IS NOT NULL
  AND last_heartbeat < now() - INTERVAL '60 seconds'
RETURNING id, workspace_id;

-- name: SetRuntimeOnline :exec
UPDATE agent_runtime SET online = $2 WHERE id = $1 AND revoked = false;
