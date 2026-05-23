-- name: CreateWorkspaceInvitation :one
INSERT INTO workspace_invitation (workspace_id, invitee_user_id, inviter_user_id, role)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetWorkspaceInvitation :one
SELECT * FROM workspace_invitation WHERE id = $1;

-- name: DeleteWorkspaceInvitation :exec
DELETE FROM workspace_invitation WHERE id = $1;

-- name: ListIncomingInvitations :many
SELECT i.*,
       w.name AS workspace_name, w.slug AS workspace_slug,
       u.name AS inviter_name, u.avatar_url AS inviter_avatar_url
FROM workspace_invitation i
JOIN workspace w ON w.id = i.workspace_id
JOIN app_user u ON u.id = i.inviter_user_id
WHERE i.invitee_user_id = $1
ORDER BY i.created_at DESC;

-- name: ListWorkspaceInvitations :many
SELECT i.*,
       u.name AS invitee_name, u.email AS invitee_email, u.avatar_url AS invitee_avatar_url
FROM workspace_invitation i
JOIN app_user u ON u.id = i.invitee_user_id
WHERE i.workspace_id = $1
ORDER BY i.created_at DESC;

-- name: DeleteInvitationsBetweenUsers :exec
DELETE FROM workspace_invitation
WHERE (invitee_user_id = $1 AND inviter_user_id = $2)
   OR (invitee_user_id = $2 AND inviter_user_id = $1);
