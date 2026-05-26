-- Plugin CRUD =================================================================

-- name: CreatePlugin :one
INSERT INTO plugin (owner_workspace_id, name, description)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetPlugin :one
SELECT * FROM plugin WHERE id = $1;

-- name: GetPluginByOwnerAndName :one
SELECT * FROM plugin
WHERE owner_workspace_id = $1 AND name = $2
  AND archived = false;

-- name: ListPluginsByOwner :many
SELECT * FROM plugin
WHERE owner_workspace_id = $1 AND archived = false
ORDER BY created_at DESC;

-- name: UpdatePluginDescription :one
UPDATE plugin
   SET description = $2, updated_at = now()
 WHERE id = $1
 RETURNING *;

-- name: UpdatePluginLatestVersion :exec
UPDATE plugin
   SET latest_version_id = $2, updated_at = now()
 WHERE id = $1;

-- name: PublishPlugin :one
UPDATE plugin
   SET visibility = 'public', published_at = now(), updated_at = now()
 WHERE id = $1
 RETURNING *;

-- name: UnpublishPlugin :one
UPDATE plugin
   SET visibility = 'private', published_at = NULL, updated_at = now()
 WHERE id = $1
 RETURNING *;

-- name: ArchivePlugin :exec
UPDATE plugin
   SET archived = true, updated_at = now()
 WHERE id = $1;

-- Plugin version ==============================================================

-- name: CreatePluginVersion :one
INSERT INTO plugin_version (plugin_id, version, manifest, blob_id, checksum_sha256)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetPluginVersion :one
SELECT * FROM plugin_version WHERE id = $1;

-- name: GetPluginVersionForRuntime :one
-- Used by daemon blob download: only returns the version if some plugin_install
-- in the runtime's workspace references the underlying plugin. Prevents a
-- daemon registered to workspace A from pulling private plugin blobs from
-- workspace B by guessing version_ids. Public plugins are NOT special-cased
-- here on purpose — a runtime should only fetch zips for plugins its
-- workspace has actually installed; daemon code doesn't need browse access.
SELECT pv.*
FROM plugin_version pv
JOIN plugin p ON p.id = pv.plugin_id
JOIN plugin_install pi ON pi.source_plugin_id = p.id
JOIN agent_runtime r ON r.workspace_id = pi.workspace_id
WHERE pv.id = $1
  AND r.id = $2
LIMIT 1;

-- name: ListPluginVersions :many
SELECT * FROM plugin_version
WHERE plugin_id = $1
ORDER BY created_at DESC;

-- Marketplace =================================================================

-- name: SearchMarketplacePlugins :many
SELECT p.* FROM plugin p
WHERE p.visibility = 'public'
  AND p.archived = false
  AND ($1::text = '' OR p.name ILIKE '%' || $1 || '%' OR p.description ILIKE '%' || $1 || '%')
ORDER BY p.published_at DESC NULLS LAST, p.created_at DESC
LIMIT $2 OFFSET $3;

-- Plugin install ==============================================================

-- name: CreatePluginInstall :one
INSERT INTO plugin_install (workspace_id, source_plugin_id, pinned_version_id, installed_by)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetPluginInstall :one
SELECT * FROM plugin_install WHERE id = $1;

-- name: GetPluginInstallByWsAndSource :one
SELECT * FROM plugin_install
WHERE workspace_id = $1 AND source_plugin_id = $2;

-- name: ListPluginInstallsByWorkspace :many
SELECT pi.*, p.name AS plugin_name, p.description AS plugin_description
FROM plugin_install pi
JOIN plugin p ON p.id = pi.source_plugin_id
WHERE pi.workspace_id = $1
ORDER BY pi.installed_at DESC;

-- name: DeletePluginInstall :execrows
DELETE FROM plugin_install WHERE id = $1 AND workspace_id = $2;

-- Agent plugin (attach) =======================================================

-- name: AttachPluginToAgent :one
INSERT INTO agent_plugin (agent_id, plugin_install_id)
VALUES ($1, $2)
ON CONFLICT (agent_id, plugin_install_id) DO UPDATE
   SET enabled = true
RETURNING *;

-- name: DetachPluginFromAgent :exec
DELETE FROM agent_plugin
WHERE agent_id = $1 AND plugin_install_id = $2;

-- name: SetAgentPluginEnabled :exec
UPDATE agent_plugin
   SET enabled = $3
 WHERE agent_id = $1 AND plugin_install_id = $2;

-- name: ListAgentPlugins :many
SELECT ap.agent_id,
       ap.plugin_install_id,
       ap.enabled,
       ap.attached_at,
       pi.source_plugin_id,
       pi.pinned_version_id,
       p.name AS plugin_name,
       p.description AS plugin_description
FROM agent_plugin ap
JOIN plugin_install pi ON pi.id = ap.plugin_install_id
JOIN plugin p ON p.id = pi.source_plugin_id
WHERE ap.agent_id = $1
ORDER BY ap.attached_at ASC;

-- Daemon overlay query: for a given agent, return the enabled plugins'
-- effective version (pinned, else plugin.latest_version_id) plus checksum.
-- The daemon uses this to assemble the overlay; returns one row per
-- attached plugin with a resolved version OR an empty row when the plugin
-- has no published version yet (latest_version_id IS NULL and pinned is null).

-- name: ListEffectivePluginsForAgent :many
-- Filters: agent has the plugin attached AND enabled, AND the source plugin
-- itself isn't archived. An archived plugin must not silently keep flowing
-- skill code into running agents — the owner archived it for a reason.
SELECT
    ap.agent_id,
    ap.plugin_install_id,
    p.id   AS plugin_id,
    p.name AS plugin_name,
    COALESCE(pi.pinned_version_id, p.latest_version_id) AS version_id,
    pv.version,
    pv.manifest,
    pv.checksum_sha256
FROM agent_plugin ap
JOIN plugin_install pi ON pi.id = ap.plugin_install_id
JOIN plugin p          ON p.id  = pi.source_plugin_id
LEFT JOIN plugin_version pv
       ON pv.id = COALESCE(pi.pinned_version_id, p.latest_version_id)
WHERE ap.agent_id = $1
  AND ap.enabled = true
  AND p.archived = false
ORDER BY ap.attached_at ASC;
