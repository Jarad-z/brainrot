-- name: CreateAuthToken :one
INSERT INTO auth_token (user_id, name, token_hash, prefix, expires_at, run_project_id)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetAuthTokenByHash :one
SELECT *
FROM auth_token
WHERE token_hash = $1
  AND revoked_at IS NULL
  AND (expires_at IS NULL OR expires_at > now());

-- name: TouchAuthTokenLastUsed :exec
UPDATE auth_token
   SET last_used_at = now()
 WHERE id = $1;

-- name: ListAuthTokensByUser :many
SELECT id, name, prefix, expires_at, revoked_at, last_used_at, created_at
FROM auth_token
WHERE user_id = $1
ORDER BY created_at DESC;

-- name: RevokeAuthToken :execrows
UPDATE auth_token
   SET revoked_at = now()
 WHERE id = $1
   AND user_id = $2
   AND revoked_at IS NULL;
