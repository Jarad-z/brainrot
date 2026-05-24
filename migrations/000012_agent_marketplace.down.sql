DROP TABLE IF EXISTS agent_install;
DROP INDEX IF EXISTS idx_agent_public;
ALTER TABLE agent
  DROP COLUMN IF EXISTS published_at,
  DROP COLUMN IF EXISTS visibility;
