DROP TABLE IF EXISTS approval_request;
DROP TABLE IF EXISTS artifact;
DROP TABLE IF EXISTS asset;
ALTER TABLE IF EXISTS agent_task_queue DROP CONSTRAINT IF EXISTS agent_task_queue_trigger_message_fk;
DROP TABLE IF EXISTS message;
DROP TABLE IF EXISTS agent_task_queue;
DROP TABLE IF EXISTS task_card;
DROP TABLE IF EXISTS project;
