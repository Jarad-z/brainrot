-- name: InsertArtifact :one
INSERT INTO artifact (project_id, task_card_id, task_run_id, filename, mime_type, size_bytes, blob_key, sha256, source)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING *;

-- name: GetArtifact :one
SELECT * FROM artifact WHERE id = $1;

-- name: ListArtifactsByProject :many
SELECT * FROM artifact WHERE project_id = $1
   AND (sqlc.arg(include_excluded)::boolean OR excluded = false)
ORDER BY created_at DESC;

-- name: ListArtifactsByCard :many
SELECT * FROM artifact
 WHERE task_card_id = $1
   AND (sqlc.arg(include_excluded)::boolean OR excluded = false)
 ORDER BY created_at DESC;

-- name: SetArtifactExcluded :exec
UPDATE artifact SET excluded = $2 WHERE id = $1;
