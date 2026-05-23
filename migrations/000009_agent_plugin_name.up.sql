-- agent.plugin_name overrides the Claude plugin name used when the daemon
-- materializes the per-(card, agent) plugin tree. NULL means "derive from
-- agent.handle". Format constraints (length, charset) are enforced in Go.
ALTER TABLE agent ADD COLUMN plugin_name TEXT;
