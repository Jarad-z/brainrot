CREATE TABLE agent_runtime (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    host            TEXT,
    os              TEXT,
    arch            TEXT,
    secret_hash     TEXT NOT NULL,
    capacity        INT NOT NULL DEFAULT 8,
    revoked         BOOLEAN NOT NULL DEFAULT false,
    online          BOOLEAN NOT NULL DEFAULT false,
    last_heartbeat  TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_runtime_workspace ON agent_runtime(workspace_id);
CREATE INDEX idx_runtime_online ON agent_runtime(workspace_id, online) WHERE online = true;

CREATE TABLE install_token (
    token_hash      TEXT PRIMARY KEY,
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    expires_at      TIMESTAMPTZ NOT NULL,
    consumed_at     TIMESTAMPTZ,
    consumed_runtime_id UUID REFERENCES agent_runtime(id) ON DELETE SET NULL
);

CREATE TABLE agent (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    runtime_id      UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE RESTRICT,
    handle          TEXT NOT NULL,
    name            TEXT NOT NULL,
    avatar_url      TEXT,
    description     TEXT NOT NULL DEFAULT '',
    instructions    TEXT NOT NULL DEFAULT '',
    backend_type    TEXT NOT NULL DEFAULT 'claude' CHECK (backend_type IN ('claude')),
    model           TEXT,
    custom_env      JSONB NOT NULL DEFAULT '{}',
    custom_args     JSONB NOT NULL DEFAULT '[]',
    mcp_config      JSONB NOT NULL DEFAULT '{}',
    archived        BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, handle)
);

CREATE INDEX idx_agent_workspace ON agent(workspace_id) WHERE archived = false;
