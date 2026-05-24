-- name: CreateAgent :one
INSERT INTO agent (
  workspace_id, runtime_id, handle, name, avatar_url,
  description, instructions, model, custom_env, custom_args, mcp_config, skills,
  plugin_name, commands, subagents, hooks
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
RETURNING *;

-- name: GetAgent :one
SELECT * FROM agent WHERE id = $1 AND archived = false;

-- name: GetAgentByHandle :one
SELECT * FROM agent
WHERE workspace_id = $1 AND lower(handle) = lower($2) AND archived = false;

-- name: ListAgentsByWorkspace :many
SELECT * FROM agent WHERE workspace_id = $1 AND archived = false ORDER BY handle;

-- name: ArchiveAgent :exec
UPDATE agent
SET archived = true,
    handle = '_archived_' || id::text,
    updated_at = now()
WHERE id = $1;

-- name: UpdateAgent :one
UPDATE agent
   SET name = $2, avatar_url = $3, description = $4, instructions = $5,
       model = $6, custom_env = $7, custom_args = $8, mcp_config = $9,
       skills = $10, plugin_name = $11,
       commands = $12, subagents = $13, hooks = $14,
       updated_at = now()
 WHERE id = $1
RETURNING *;
