CREATE TABLE project_template (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    source_project_id   UUID REFERENCES project(id) ON DELETE SET NULL,
    owner_workspace_id  UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    latest_version_id   UUID,
    visibility          TEXT NOT NULL DEFAULT 'private'
                            CHECK (visibility IN ('private','public')),
    published_at        TIMESTAMPTZ,
    archived            BOOLEAN NOT NULL DEFAULT false,
    created_by          UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_template_owner ON project_template(owner_workspace_id) WHERE archived = false;
CREATE INDEX idx_template_public ON project_template(visibility, published_at DESC)
    WHERE visibility = 'public' AND archived = false;

CREATE TABLE project_template_version (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    template_id      UUID NOT NULL REFERENCES project_template(id) ON DELETE CASCADE,
    version          TEXT NOT NULL,
    manifest         JSONB NOT NULL,
    checksum_sha256  TEXT NOT NULL,
    created_by       UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(template_id, version)
);

-- latest_version_id is set after a version row exists; add the FK now that the
-- referenced table exists.
ALTER TABLE project_template
    ADD CONSTRAINT project_template_latest_version_fk
    FOREIGN KEY (latest_version_id) REFERENCES project_template_version(id) ON DELETE SET NULL;

CREATE TABLE project_fork (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    target_workspace_id UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    target_project_id   UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    source_template_id  UUID REFERENCES project_template(id) ON DELETE SET NULL,
    source_version_id   UUID REFERENCES project_template_version(id) ON DELETE SET NULL,
    forked_by           UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    forked_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_fork_target_project ON project_fork(target_project_id);
