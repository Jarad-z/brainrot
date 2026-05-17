-- Collapse approved_with_edits back to approved so the narrower constraint holds.
UPDATE approval_request
   SET status = 'approved'
 WHERE status = 'approved_with_edits';

ALTER TABLE approval_request DROP CONSTRAINT approval_request_status_check;
ALTER TABLE approval_request
  ADD CONSTRAINT approval_request_status_check
  CHECK (status IN ('pending','approved','denied','timeout'));
