CREATE TABLE project (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    archived        BOOLEAN NOT NULL DEFAULT false,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_project_workspace ON project(workspace_id) WHERE archived = false;

CREATE TABLE task_card (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    title           TEXT NOT NULL,
    summary         TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','done')),
    sort_order      DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at         TIMESTAMPTZ
);
CREATE INDEX idx_task_project ON task_card(project_id, sort_order);
CREATE INDEX idx_task_status ON task_card(project_id, status);

CREATE TABLE agent_task_queue (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    agent_id        UUID NOT NULL REFERENCES agent(id) ON DELETE RESTRICT,
    runtime_id      UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE RESTRICT,
    trigger_message_id UUID,
    session_id      TEXT,
    agent_snapshot  JSONB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending','claimed','running','awaiting_approval','done','failed','canceled')),
    error           TEXT,
    metadata        JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at      TIMESTAMPTZ,
    started_at      TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ
);
CREATE UNIQUE INDEX idx_task_queue_card_active
    ON agent_task_queue(task_card_id)
    WHERE status IN ('pending','claimed','running','awaiting_approval');
CREATE INDEX idx_task_queue_runtime_pending
    ON agent_task_queue(runtime_id, created_at)
    WHERE status = 'pending';

CREATE TABLE message (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('user','agent','system')),
    author_user_id  UUID REFERENCES app_user(id) ON DELETE SET NULL,
    author_agent_id UUID REFERENCES agent(id) ON DELETE SET NULL,
    content         JSONB NOT NULL,
    task_run_id     UUID REFERENCES agent_task_queue(id) ON DELETE SET NULL,
    seq             INT,
    metadata        JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (
        (role='user'   AND author_user_id  IS NOT NULL AND author_agent_id IS NULL) OR
        (role='agent'  AND author_agent_id IS NOT NULL AND author_user_id  IS NULL
                       AND task_run_id     IS NOT NULL AND seq             IS NOT NULL) OR
        (role='system' AND author_user_id  IS NULL     AND author_agent_id IS NULL)
    )
);
CREATE INDEX idx_message_card ON message(task_card_id, created_at);
CREATE UNIQUE INDEX idx_message_run_seq
  ON message(task_run_id, seq) WHERE task_run_id IS NOT NULL;

ALTER TABLE agent_task_queue
  ADD CONSTRAINT agent_task_queue_trigger_message_fk
  FOREIGN KEY (trigger_message_id) REFERENCES message(id) ON DELETE SET NULL;

CREATE TABLE asset (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    filename        TEXT NOT NULL,
    mime_type       TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    blob_key        TEXT NOT NULL,
    sha256          TEXT NOT NULL,
    uploaded_by     UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_asset_project ON asset(project_id, created_at DESC);

CREATE TABLE artifact (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    task_card_id    UUID REFERENCES task_card(id) ON DELETE SET NULL,
    task_run_id     UUID REFERENCES agent_task_queue(id) ON DELETE SET NULL,
    filename        TEXT NOT NULL,
    mime_type       TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    blob_key        TEXT NOT NULL,
    sha256          TEXT NOT NULL,
    source          TEXT NOT NULL CHECK (source IN ('auto','manual')),
    excluded        BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_artifact_project ON artifact(project_id, created_at DESC) WHERE excluded = false;
CREATE INDEX idx_artifact_card ON artifact(task_card_id) WHERE task_card_id IS NOT NULL;

CREATE TABLE approval_request (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id          UUID NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    tool_name       TEXT NOT NULL,
    tool_input      JSONB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending','approved','denied','timeout')),
    decided_by      UUID REFERENCES app_user(id) ON DELETE SET NULL,
    decided_at      TIMESTAMPTZ,
    decision_note   TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX idx_approval_one_pending_per_run
  ON approval_request(run_id) WHERE status = 'pending';
CREATE INDEX idx_approval_card ON approval_request(task_card_id, created_at DESC);
