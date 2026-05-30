-- name: CreateProjectTemplate :one
INSERT INTO project_template (source_project_id, owner_workspace_id, name, description, created_by)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetProjectTemplate :one
SELECT * FROM project_template WHERE id = $1 AND archived = false;

-- name: GetTemplateBySourceProject :one
SELECT * FROM project_template
WHERE source_project_id = $1 AND owner_workspace_id = $2 AND archived = false;

-- name: ListTemplatesByWorkspace :many
SELECT * FROM project_template
WHERE owner_workspace_id = $1 AND archived = false
ORDER BY created_at DESC;

-- name: SetTemplateVisibility :exec
UPDATE project_template
SET visibility = $2,
    published_at = CASE WHEN $2 = 'public' THEN COALESCE(published_at, now()) ELSE published_at END,
    updated_at = now()
WHERE id = $1;

-- name: SetTemplateLatestVersion :exec
UPDATE project_template SET latest_version_id = $2, updated_at = now() WHERE id = $1;

-- name: CreateProjectTemplateVersion :one
INSERT INTO project_template_version (template_id, version, manifest, checksum_sha256, created_by)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetProjectTemplateVersion :one
SELECT * FROM project_template_version WHERE id = $1;

-- name: ListVersionsByTemplate :many
SELECT id, template_id, version, checksum_sha256, created_at
FROM project_template_version
WHERE template_id = $1
ORDER BY created_at DESC;

-- name: SearchPublicTemplates :many
SELECT t.id, t.owner_workspace_id, t.name, t.description, t.visibility, t.published_at,
       t.latest_version_id, t.created_at,
       u.id AS publisher_id, u.name AS publisher_name, u.avatar_url AS publisher_avatar_url
FROM project_template t
JOIN workspace w ON w.id = t.owner_workspace_id
JOIN app_user u ON u.id = w.owner_id
WHERE t.visibility = 'public' AND t.archived = false
  AND (
    sqlc.narg('q')::text IS NULL
    OR t.name ILIKE '%' || sqlc.narg('q')::text || '%'
    OR t.description ILIKE '%' || sqlc.narg('q')::text || '%'
  )
ORDER BY t.published_at DESC NULLS LAST
LIMIT sqlc.arg('lim') OFFSET sqlc.arg('off');

-- name: GetPublicTemplate :one
SELECT t.id, t.owner_workspace_id, t.name, t.description, t.visibility, t.published_at,
       t.latest_version_id, t.created_at,
       u.id AS publisher_id, u.name AS publisher_name, u.avatar_url AS publisher_avatar_url
FROM project_template t
JOIN workspace w ON w.id = t.owner_workspace_id
JOIN app_user u ON u.id = w.owner_id
WHERE t.id = $1 AND t.visibility = 'public' AND t.archived = false;

-- name: CreateProjectFork :one
INSERT INTO project_fork (target_workspace_id, target_project_id, source_template_id, source_version_id, forked_by)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: ListTaskCardsForClone :many
-- Raw task_card rows (no busy/agents enrichment) ordered for deterministic
-- cloning. Named distinctly from tasks.sql's ListTaskCardsByProject, which
-- returns an enriched row type consumed by the task list UI.
SELECT * FROM task_card WHERE project_id = $1 ORDER BY sort_order, created_at;

-- name: InsertHistoricalRun :one
-- Synthetic terminal run row for cloned history. status='done' so the daemon
-- never re-claims it (ClaimPendingTasks filters status='pending'); metadata
-- marks it as cloned.
INSERT INTO agent_task_queue
  (workspace_id, task_card_id, agent_id, runtime_id, agent_snapshot, status, metadata, finished_at)
VALUES ($1, $2, $3, $4, $5, 'done', '{"cloned_from_history": true}'::jsonb, now())
RETURNING *;

-- name: InsertClonedUserMessage :one
INSERT INTO message (task_card_id, role, author_user_id, content, metadata, created_at)
VALUES ($1, 'user', $2, $3, $4, $5) RETURNING *;

-- name: InsertClonedAgentMessage :one
INSERT INTO message (task_card_id, role, author_agent_id, content, task_run_id, seq, metadata, created_at)
VALUES ($1, 'agent', $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: InsertClonedSystemMessage :one
INSERT INTO message (task_card_id, role, content, metadata, created_at)
VALUES ($1, 'system', $2, $3, $4) RETURNING *;
