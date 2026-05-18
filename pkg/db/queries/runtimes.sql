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
UPDATE agent_runtime SET online = false
WHERE online = true
  AND (last_heartbeat IS NULL OR last_heartbeat < now() - INTERVAL '60 seconds')
RETURNING id, workspace_id;

-- name: SetRuntimeOnline :exec
UPDATE agent_runtime SET online = $2 WHERE id = $1 AND revoked = false;
