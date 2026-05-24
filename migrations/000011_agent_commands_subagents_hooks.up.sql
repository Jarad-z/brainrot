-- agent commands / subagents / hooks: extend the agent record so the daemon
-- can materialize a full Claude Code plugin tree (skills + commands +
-- subagents + hooks), not just skills. Format constraints (count caps,
-- per-item size caps, name regex) are enforced in Go.
ALTER TABLE agent ADD COLUMN commands  JSONB NOT NULL DEFAULT '[]';
ALTER TABLE agent ADD COLUMN subagents JSONB NOT NULL DEFAULT '[]';
ALTER TABLE agent ADD COLUMN hooks     JSONB NOT NULL DEFAULT '{}';
