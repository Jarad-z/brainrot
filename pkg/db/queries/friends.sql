-- name: GetRelationship :one
SELECT * FROM user_relationship
WHERE user_lo = LEAST($1::uuid, $2::uuid) AND user_hi = GREATEST($1::uuid, $2::uuid);

-- name: UpsertPendingRelationship :exec
INSERT INTO user_relationship (user_lo, user_hi, status, actor_id)
VALUES (LEAST($1::uuid, $2::uuid), GREATEST($1::uuid, $2::uuid), 'pending', $1::uuid)
ON CONFLICT (user_lo, user_hi) DO NOTHING;

-- name: SetRelationshipAccepted :exec
UPDATE user_relationship
SET status = 'accepted', actor_id = $3, updated_at = now()
WHERE user_lo = LEAST($1::uuid, $2::uuid) AND user_hi = GREATEST($1::uuid, $2::uuid)
  AND status = 'pending';

-- name: DeleteRelationship :exec
DELETE FROM user_relationship
WHERE user_lo = LEAST($1::uuid, $2::uuid) AND user_hi = GREATEST($1::uuid, $2::uuid);

-- name: UpsertBlockRelationship :exec
INSERT INTO user_relationship (user_lo, user_hi, status, actor_id)
VALUES (LEAST($1::uuid, $2::uuid), GREATEST($1::uuid, $2::uuid), 'blocked', $1::uuid)
ON CONFLICT (user_lo, user_hi)
DO UPDATE SET status = 'blocked', actor_id = $1::uuid, updated_at = now();

-- name: ListIncomingPendingRequests :many
SELECT r.*, u.email, u.name, u.avatar_url
FROM user_relationship r
JOIN app_user u ON u.id = CASE WHEN r.user_lo = $1::uuid THEN r.user_hi ELSE r.user_lo END
WHERE (r.user_lo = $1::uuid OR r.user_hi = $1::uuid)
  AND r.status = 'pending'
  AND r.actor_id <> $1::uuid
ORDER BY r.created_at DESC;

-- name: ListFriends :many
SELECT r.*, u.id AS other_id, u.email, u.name, u.avatar_url
FROM user_relationship r
JOIN app_user u ON u.id = CASE WHEN r.user_lo = $1::uuid THEN r.user_hi ELSE r.user_lo END
WHERE (r.user_lo = $1::uuid OR r.user_hi = $1::uuid)
  AND r.status = 'accepted'
ORDER BY u.name;

-- name: ListBlockedByMe :many
SELECT r.*, u.id AS other_id, u.email, u.name, u.avatar_url
FROM user_relationship r
JOIN app_user u ON u.id = CASE WHEN r.user_lo = $1::uuid THEN r.user_hi ELSE r.user_lo END
WHERE (r.user_lo = $1::uuid OR r.user_hi = $1::uuid)
  AND r.status = 'blocked'
  AND r.actor_id = $1::uuid
ORDER BY u.name;
