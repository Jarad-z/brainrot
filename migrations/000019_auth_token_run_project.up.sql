-- Per-run agent PATs (minted in runtime.ClaimTasks) are confined to the project
-- of the run they belong to. NULL = an unscoped token (human CLI / browser PAT):
-- those keep their existing workspace-RBAC-only behavior. A non-NULL value means
-- "this token may only create/dispatch cards within this project" — enforced in
-- the service layer.
ALTER TABLE auth_token
  ADD COLUMN run_project_id UUID REFERENCES project(id) ON DELETE CASCADE;
