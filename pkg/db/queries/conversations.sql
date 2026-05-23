-- name: GetOrCreateConversation :one
INSERT INTO conversation (user_lo, user_hi)
VALUES (LEAST($1::uuid, $2::uuid), GREATEST($1::uuid, $2::uuid))
ON CONFLICT (user_lo, user_hi) DO UPDATE SET user_lo = EXCLUDED.user_lo
RETURNING *;

-- name: GetConversation :one
SELECT * FROM conversation WHERE id = $1;

-- name: ListConversationsForUser :many
SELECT c.*,
       u.id AS peer_id, u.name AS peer_name, u.email AS peer_email, u.avatar_url AS peer_avatar_url,
       COALESCE(rs.last_read_at, 'epoch'::timestamptz) AS last_read_at,
       (SELECT COUNT(*) FROM direct_message dm
        WHERE dm.conversation_id = c.id
          AND dm.sender_id <> $1::uuid
          AND dm.created_at > COALESCE(rs.last_read_at, 'epoch'::timestamptz)) AS unread_count,
       COALESCE((SELECT body FROM direct_message dm
        WHERE dm.conversation_id = c.id
        ORDER BY dm.created_at DESC LIMIT 1), ''::text)::text AS last_message_preview
FROM conversation c
JOIN app_user u ON u.id = CASE WHEN c.user_lo = $1::uuid THEN c.user_hi ELSE c.user_lo END
LEFT JOIN conversation_read_state rs ON rs.conversation_id = c.id AND rs.user_id = $1::uuid
WHERE c.user_lo = $1::uuid OR c.user_hi = $1::uuid
ORDER BY c.last_message_at DESC NULLS LAST;

-- name: InsertDirectMessage :one
INSERT INTO direct_message (conversation_id, sender_id, body)
VALUES ($1, $2, $3)
RETURNING *;

-- name: TouchConversationLastMessageAt :exec
UPDATE conversation SET last_message_at = now() WHERE id = $1;

-- name: GetMessagesBefore :many
SELECT * FROM direct_message
WHERE conversation_id = $1
  AND (sqlc.narg('before')::timestamptz IS NULL OR created_at < sqlc.narg('before')::timestamptz)
ORDER BY created_at DESC
LIMIT sqlc.arg('lim');

-- name: UpsertReadState :exec
INSERT INTO conversation_read_state (conversation_id, user_id, last_read_at)
VALUES ($1, $2, $3)
ON CONFLICT (conversation_id, user_id)
DO UPDATE SET last_read_at = GREATEST(conversation_read_state.last_read_at, EXCLUDED.last_read_at);
