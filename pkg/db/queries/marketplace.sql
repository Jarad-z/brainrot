-- name: PublishAgent :exec
UPDATE agent
SET visibility = 'public',
    published_at = COALESCE(published_at, now()),
    description = COALESCE(sqlc.narg('description')::text, description),
    updated_at = now()
WHERE id = $1;

-- name: UnpublishAgent :exec
UPDATE agent
SET visibility = 'private',
    updated_at = now()
WHERE id = $1;

-- name: SearchPublicAgents :many
SELECT a.id, a.workspace_id, a.runtime_id, a.handle, a.name, a.avatar_url, a.description,
       a.instructions, a.backend_type, a.model, a.custom_env, a.custom_args, a.mcp_config,
       a.archived, a.created_at, a.updated_at,
       a.skills, a.plugin_name, a.commands, a.subagents, a.hooks,
       a.visibility, a.published_at,
       u.id AS publisher_id, u.name AS publisher_name, u.avatar_url AS publisher_avatar_url,
       (SELECT COUNT(*) FROM agent_install ai WHERE ai.source_agent_id = a.id)::int AS install_count
FROM agent a
JOIN agent_runtime r ON r.id = a.runtime_id
JOIN app_user u ON u.id = r.user_id
WHERE a.visibility = 'public'
  AND a.archived = false
  AND (
    sqlc.narg('q')::text IS NULL
    OR a.handle ILIKE '%' || sqlc.narg('q')::text || '%'
    OR a.description ILIKE '%' || sqlc.narg('q')::text || '%'
    OR a.name ILIKE '%' || sqlc.narg('q')::text || '%'
  )
ORDER BY install_count DESC, a.published_at DESC NULLS LAST
LIMIT sqlc.arg('lim')
OFFSET sqlc.arg('off');

-- name: GetPublicAgent :one
SELECT a.id, a.workspace_id, a.runtime_id, a.handle, a.name, a.avatar_url, a.description,
       a.instructions, a.backend_type, a.model, a.custom_env, a.custom_args, a.mcp_config,
       a.archived, a.created_at, a.updated_at,
       a.skills, a.plugin_name, a.commands, a.subagents, a.hooks,
       a.visibility, a.published_at,
       u.id AS publisher_id, u.name AS publisher_name, u.avatar_url AS publisher_avatar_url,
       (SELECT COUNT(*) FROM agent_install ai WHERE ai.source_agent_id = a.id)::int AS install_count
FROM agent a
JOIN agent_runtime r ON r.id = a.runtime_id
JOIN app_user u ON u.id = r.user_id
WHERE a.id = $1 AND a.visibility = 'public' AND a.archived = false;

-- name: CreateAgentInstall :one
INSERT INTO agent_install (workspace_id, source_agent_id, alias_handle, installed_by)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetAgentInstall :one
SELECT * FROM agent_install WHERE id = $1;

-- name: DeleteAgentInstall :exec
DELETE FROM agent_install WHERE id = $1;

-- name: ListInstallsByWorkspace :many
SELECT i.*,
       a.handle AS source_handle, a.name AS source_name, a.avatar_url AS source_avatar_url,
       a.description AS source_description, a.archived AS source_archived,
       a.visibility AS source_visibility, a.runtime_id AS source_runtime_id,
       r.user_id AS publisher_id, u.name AS publisher_name
FROM agent_install i
JOIN agent a ON a.id = i.source_agent_id
JOIN agent_runtime r ON r.id = a.runtime_id
JOIN app_user u ON u.id = r.user_id
WHERE i.workspace_id = $1
ORDER BY i.installed_at DESC;

-- name: GetInstallByAliasInWorkspace :one
-- Used by mention validation: resolve "@handle" within a workspace to an install row
-- where COALESCE(alias_handle, source_agent.handle) = $2.
SELECT i.*, a.runtime_id, a.workspace_id AS source_workspace_id, a.handle AS source_handle
FROM agent_install i
JOIN agent a ON a.id = i.source_agent_id
WHERE i.workspace_id = $1
  AND COALESCE(i.alias_handle, a.handle) = $2
  AND a.archived = false;

-- name: ListEffectiveHandlesInWorkspace :many
-- Used for handle-conflict detection at install time.
-- Returns (handle_or_alias, kind) for everything that occupies a handle in this ws.
SELECT ag.handle AS h, 'own'::text AS kind
FROM agent ag
WHERE ag.workspace_id = $1 AND ag.archived = false
UNION ALL
SELECT COALESCE(i.alias_handle, a.handle) AS h, 'install'::text AS kind
FROM agent_install i
JOIN agent a ON a.id = i.source_agent_id
WHERE i.workspace_id = $1 AND a.archived = false;

-- name: CountInstallsForAgent :one
SELECT COUNT(*)::int FROM agent_install WHERE source_agent_id = $1;
