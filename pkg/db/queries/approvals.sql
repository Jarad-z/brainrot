-- name: CreateApproval :one
INSERT INTO approval_request (run_id, task_card_id, tool_name, tool_input, expires_at)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: DecideApproval :one
UPDATE approval_request
   SET status = $2, decided_by = $3, decided_at = now(), decision_note = $4
 WHERE id = $1 AND status = 'pending'
RETURNING *;

-- name: GetApproval :one
SELECT * FROM approval_request WHERE id = $1;

-- name: ListApprovalsByCard :many
SELECT * FROM approval_request WHERE task_card_id = $1 ORDER BY created_at DESC;

-- name: ListApprovalsByWorkspace :many
SELECT ar.*, tc.project_id, tc.title AS task_title, p.name AS project_name,
       r.agent_id, ag.handle AS agent_handle
  FROM approval_request ar
  JOIN task_card tc ON tc.id = ar.task_card_id
  JOIN project p    ON p.id = tc.project_id
  JOIN agent_task_queue r ON r.id = ar.run_id
  JOIN agent ag     ON ag.id = r.agent_id
 WHERE p.workspace_id = $1
   AND (sqlc.arg(status_filter)::text = '' OR ar.status = sqlc.arg(status_filter)::text)
 ORDER BY ar.created_at DESC;

-- name: CountPendingApprovalsForUser :one
SELECT count(*)
  FROM approval_request ar
  JOIN task_card tc ON tc.id = ar.task_card_id
  JOIN project p    ON p.id = tc.project_id
  JOIN workspace_member m ON m.workspace_id = p.workspace_id
 WHERE m.user_id = $1
   AND ar.status = 'pending'
   AND ar.expires_at > now();

-- name: ListPendingApprovalsForUser :many
SELECT ar.*, tc.project_id, tc.title AS task_title, p.name AS project_name,
       p.workspace_id, r.agent_id, ag.handle AS agent_handle
  FROM approval_request ar
  JOIN task_card tc ON tc.id = ar.task_card_id
  JOIN project p    ON p.id = tc.project_id
  JOIN workspace_member m ON m.workspace_id = p.workspace_id
  JOIN agent_task_queue r ON r.id = ar.run_id
  JOIN agent ag     ON ag.id = r.agent_id
 WHERE m.user_id = $1
   AND ar.status = 'pending'
   AND ar.expires_at > now()
 ORDER BY ar.created_at DESC;

-- name: TimeoutExpiredApprovals :many
UPDATE approval_request
   SET status = 'timeout'
 WHERE status = 'pending' AND expires_at < now()
RETURNING id, run_id;
