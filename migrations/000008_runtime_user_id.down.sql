DROP INDEX IF EXISTS idx_runtime_user;
DROP INDEX IF EXISTS idx_runtime_workspace_user;
ALTER TABLE agent_runtime DROP COLUMN IF EXISTS user_id;
