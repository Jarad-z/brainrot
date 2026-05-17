-- Revert any expanded statuses back to 'open' so the narrower constraint holds.
UPDATE task_card
   SET status = 'open',
       done_at = NULL,
       updated_at = now()
 WHERE status NOT IN ('open','done');

ALTER TABLE task_card DROP CONSTRAINT task_card_status_check;
ALTER TABLE task_card
  ADD CONSTRAINT task_card_status_check
  CHECK (status IN ('open','done'));
