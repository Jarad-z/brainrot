DROP TABLE IF EXISTS project_fork;
ALTER TABLE project_template DROP CONSTRAINT IF EXISTS project_template_latest_version_fk;
DROP TABLE IF EXISTS project_template_version;
DROP TABLE IF EXISTS project_template;
