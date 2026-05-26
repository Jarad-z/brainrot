-- Plugin system (additive overlay on top of agent.skills/commands/subagents/hooks).
--
-- Mental model:
--   plugin           — a reusable bundle authored once, owned by a workspace.
--   plugin_version   — an immutable snapshot of a plugin's content (zip blob + manifest).
--   plugin_install   — a workspace "installs" a plugin (possibly published by another ws).
--   agent_plugin     — an agent attaches one of its workspace's installs.
--
-- Daemon at task claim time overlays attached plugins' skills/commands/agents/hooks
-- on top of the agent's own (writeAgentPlugin in internal/daemon/backend/claude/).
-- Agent intrinsics win on name conflict; between plugins, first-attached wins.

CREATE TABLE plugin (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_workspace_id  UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    latest_version_id   UUID, -- nullable; FK added after plugin_version exists
    visibility          TEXT NOT NULL DEFAULT 'private'
                          CHECK (visibility IN ('private', 'public')),
    published_at        TIMESTAMPTZ,
    archived            BOOLEAN NOT NULL DEFAULT false,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- A workspace cannot own two plugins with the same name.
    UNIQUE (owner_workspace_id, name),
    -- Plugin name regex enforced in Go; redundant SQL guard rejects the
    -- worst path-traversal shapes at the schema level.
    CHECK (name ~ '^[a-z][a-z0-9-]{0,63}$')
);

CREATE INDEX idx_plugin_owner_ws ON plugin(owner_workspace_id);
CREATE INDEX idx_plugin_public   ON plugin(published_at DESC)
  WHERE visibility = 'public' AND archived = false;

CREATE TABLE plugin_version (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    plugin_id           UUID NOT NULL REFERENCES plugin(id) ON DELETE CASCADE,
    version             TEXT NOT NULL,
    manifest            JSONB NOT NULL,           -- the parsed plugin.json
    blob_id             UUID NOT NULL,            -- FK to blob store (no constraint — blob lifecycle is operational, not relational)
    checksum_sha256     TEXT NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (plugin_id, version),
    -- Semver regex (lenient — `1.0.0`, `1.0.0-rc.1`, `1.0.0+meta`).
    CHECK (version ~ '^[0-9]+(\.[0-9]+){0,2}([-+][0-9A-Za-z.-]+)*$')
);

CREATE INDEX idx_plugin_version_plugin ON plugin_version(plugin_id, created_at DESC);

-- Now that plugin_version exists, point plugin.latest_version_id at it.
ALTER TABLE plugin
    ADD CONSTRAINT plugin_latest_version_fk
    FOREIGN KEY (latest_version_id) REFERENCES plugin_version(id) ON DELETE SET NULL;

CREATE TABLE plugin_install (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id        UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    source_plugin_id    UUID NOT NULL REFERENCES plugin(id) ON DELETE CASCADE,
    pinned_version_id   UUID REFERENCES plugin_version(id) ON DELETE SET NULL,
    installed_by        UUID REFERENCES app_user(id) ON DELETE SET NULL,
    installed_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, source_plugin_id)
);

CREATE INDEX idx_plugin_install_ws ON plugin_install(workspace_id);

CREATE TABLE agent_plugin (
    agent_id            UUID NOT NULL REFERENCES agent(id) ON DELETE CASCADE,
    plugin_install_id   UUID NOT NULL REFERENCES plugin_install(id) ON DELETE CASCADE,
    enabled             BOOLEAN NOT NULL DEFAULT true,
    attached_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, plugin_install_id)
);

CREATE INDEX idx_agent_plugin_agent ON agent_plugin(agent_id);
