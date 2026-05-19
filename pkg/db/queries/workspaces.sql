-- name: CreateWorkspace :one
INSERT INTO workspace (name, slug, owner_id) VALUES ($1, $2, $3) RETURNING *;

-- name: AddMember :exec
INSERT INTO workspace_member (workspace_id, user_id, role) VALUES ($1, $2, $3);

-- name: ListWorkspacesForUser :many
SELECT w.* FROM workspace w
JOIN workspace_member m ON m.workspace_id = w.id
WHERE m.user_id = $1
ORDER BY w.created_at DESC;

-- name: GetWorkspaceWithRole :one
SELECT w.*, m.role
FROM workspace w
JOIN workspace_member m ON m.workspace_id = w.id
WHERE w.id = $1 AND m.user_id = $2;

-- name: ListMembers :many
SELECT m.workspace_id, m.user_id, m.role, m.joined_at,
       u.email, u.name, u.avatar_url
FROM workspace_member m
JOIN app_user u ON u.id = m.user_id
WHERE m.workspace_id = $1
ORDER BY m.joined_at;

-- name: UpdateMemberRole :exec
UPDATE workspace_member SET role = $3
WHERE workspace_id = $1 AND user_id = $2;

-- name: DeleteMember :exec
DELETE FROM workspace_member WHERE workspace_id = $1 AND user_id = $2;

-- name: GetMemberRole :one
SELECT role FROM workspace_member WHERE workspace_id = $1 AND user_id = $2;

-- name: UpdateWorkspace :one
UPDATE workspace
   SET name = COALESCE(sqlc.narg('name')::text, name),
       slug = COALESCE(sqlc.narg('slug')::text, slug),
       updated_at = now()
 WHERE id = $1
RETURNING *;

-- name: CountWorkspaceOwners :one
SELECT COUNT(*)::int AS n
  FROM workspace_member
 WHERE workspace_id = $1
   AND role = 'owner';
