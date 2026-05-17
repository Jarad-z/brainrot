ALTER TABLE task_card DROP CONSTRAINT task_card_status_check;
ALTER TABLE task_card
  ADD CONSTRAINT task_card_status_check
  CHECK (status IN ('open','in_progress','done','blocked','archived'));
