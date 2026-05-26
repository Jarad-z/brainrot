DROP TABLE IF EXISTS agent_plugin;
DROP TABLE IF EXISTS plugin_install;
ALTER TABLE IF EXISTS plugin DROP CONSTRAINT IF EXISTS plugin_latest_version_fk;
DROP TABLE IF EXISTS plugin_version;
DROP TABLE IF EXISTS plugin;
