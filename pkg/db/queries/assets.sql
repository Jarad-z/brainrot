-- name: InsertAsset :one
INSERT INTO asset (project_id, filename, mime_type, size_bytes, blob_key, sha256, uploaded_by)
VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING *;

-- name: GetAsset :one
SELECT * FROM asset WHERE id = $1;

-- name: ListAssetsByProject :many
SELECT * FROM asset WHERE project_id = $1 ORDER BY created_at DESC;

-- name: DeleteAsset :exec
DELETE FROM asset WHERE id = $1;
