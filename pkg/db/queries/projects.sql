-- name: CreateProject :one
INSERT INTO project (workspace_id, name, description, created_by)
VALUES ($1, $2, $3, $4) RETURNING *;

-- name: GetProject :one
SELECT * FROM project WHERE id = $1 AND archived = false;

-- name: ListProjectsByWorkspace :many
SELECT * FROM project WHERE workspace_id = $1 AND archived = false ORDER BY created_at DESC;

-- name: ArchiveProject :exec
UPDATE project SET archived = true, updated_at = now() WHERE id = $1;
