-- Allow agents to exist without a runtime ("unbound"), so a fork into a
-- workspace with no daemon never fails. agent_task_queue.runtime_id stays
-- NOT NULL — it is the dispatch guard, so an unbound agent can never be claimed.
ALTER TABLE agent ALTER COLUMN runtime_id DROP NOT NULL;
