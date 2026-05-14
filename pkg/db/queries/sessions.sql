-- name: CreateSession :one
INSERT INTO user_session (token_hash, user_id, expires_at)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetSessionByTokenHash :one
SELECT s.*, u.id AS user_id_ret, u.email
FROM user_session s
JOIN app_user u ON u.id = s.user_id
WHERE s.token_hash = $1 AND s.expires_at > now();

-- name: DeleteSession :exec
DELETE FROM user_session WHERE token_hash = $1;

-- name: DeleteExpiredSessions :exec
DELETE FROM user_session WHERE expires_at < now();
