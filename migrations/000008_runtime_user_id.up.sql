-- agent_runtime is now per-(workspace, user). Each member runs their own
-- runtime on their own machine. Agents implicitly belong to whichever user
-- owns the runtime they're attached to.

ALTER TABLE agent_runtime
    ADD COLUMN user_id UUID REFERENCES app_user(id) ON DELETE CASCADE;

-- Backfill from install_token.consumed_runtime_id → created_by. Tokens are
-- the only link we have from runtime to user post-creation.
UPDATE agent_runtime r
SET user_id = it.created_by
FROM install_token it
WHERE it.consumed_runtime_id = r.id
  AND r.user_id IS NULL;

-- Orphan runtimes (no install_token link, e.g. test fixtures, manual inserts)
-- and any agents pinned to them get dropped. The desktop zero-touch flow will
-- recreate them on next launch.
DELETE FROM agent WHERE runtime_id IN (SELECT id FROM agent_runtime WHERE user_id IS NULL);
DELETE FROM agent_runtime WHERE user_id IS NULL;

ALTER TABLE agent_runtime ALTER COLUMN user_id SET NOT NULL;

-- At most one active runtime per (workspace, user). Revoked rows are excluded
-- so re-registration after revoke doesn't collide.
CREATE UNIQUE INDEX idx_runtime_workspace_user
    ON agent_runtime(workspace_id, user_id)
    WHERE revoked = false;

CREATE INDEX idx_runtime_user ON agent_runtime(user_id);
