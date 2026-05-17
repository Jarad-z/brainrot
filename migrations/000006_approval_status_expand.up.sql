ALTER TABLE approval_request DROP CONSTRAINT approval_request_status_check;
ALTER TABLE approval_request
  ADD CONSTRAINT approval_request_status_check
  CHECK (status IN ('pending','approved','denied','approved_with_edits','timeout'));
