-- 1) Agent 加 visibility(默认 private 不打破现有行为) + published_at
-- 注:agent.description 在 migration 000003 已存在(TEXT NOT NULL DEFAULT ''),
-- 复用该列承担 marketplace 卡片描述,不重复添加。
ALTER TABLE agent
  ADD COLUMN visibility TEXT NOT NULL DEFAULT 'private'
    CHECK (visibility IN ('private', 'public')),
  ADD COLUMN published_at TIMESTAMPTZ;

CREATE INDEX idx_agent_public ON agent(published_at DESC)
  WHERE visibility = 'public' AND archived = false;

-- 2) Install 记录 — 安装方 ws 对 publisher agent 的引用
-- 注:installed_by 由 plan 的 NOT NULL 调整为 NULL,以兼容 ON DELETE SET NULL 语义。
CREATE TABLE agent_install (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
  source_agent_id UUID NOT NULL REFERENCES agent(id) ON DELETE CASCADE,
  alias_handle    TEXT,
  installed_by    UUID REFERENCES app_user(id) ON DELETE SET NULL,
  installed_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, source_agent_id),
  CHECK (alias_handle IS NULL OR alias_handle ~ '^[a-z0-9][a-z0-9_-]{0,31}$')
);
CREATE INDEX idx_agent_install_ws ON agent_install(workspace_id);
