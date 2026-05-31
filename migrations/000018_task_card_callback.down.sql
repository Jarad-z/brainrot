DROP INDEX IF EXISTS idx_task_card_main_per_project;
ALTER TABLE task_card DROP COLUMN IF EXISTS auto_callback;
ALTER TABLE task_card DROP COLUMN IF EXISTS manager_agent_id;
ALTER TABLE task_card DROP COLUMN IF EXISTS kind;
