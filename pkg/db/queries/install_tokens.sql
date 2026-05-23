-- name: CreateInstallToken :exec
INSERT INTO install_token (token_hash, workspace_id, created_by, expires_at)
VALUES ($1, $2, $3, $4);

-- name: ConsumeInstallToken :one
UPDATE install_token
   SET consumed_at = now(), consumed_runtime_id = $2
 WHERE token_hash = $1
   AND consumed_at IS NULL
   AND expires_at > now()
RETURNING workspace_id, created_by;
