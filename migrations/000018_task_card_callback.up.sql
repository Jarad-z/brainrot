-- task_card gains: kind (main vs normal), the manager agent living in a main card,
-- and a per-card auto-callback toggle. A partial unique index guarantees at most
-- one main card per project.
ALTER TABLE task_card
    ADD COLUMN kind TEXT NOT NULL DEFAULT 'normal'
        CHECK (kind IN ('main','normal'));

ALTER TABLE task_card
    ADD COLUMN manager_agent_id UUID REFERENCES agent(id) ON DELETE SET NULL;

ALTER TABLE task_card
    ADD COLUMN auto_callback BOOLEAN NOT NULL DEFAULT false;

CREATE UNIQUE INDEX idx_task_card_main_per_project
    ON task_card(project_id) WHERE kind = 'main';
