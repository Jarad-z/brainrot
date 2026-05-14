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

-- name: TimeoutExpiredApprovals :many
UPDATE approval_request
   SET status = 'timeout'
 WHERE status = 'pending' AND expires_at < now()
RETURNING id, run_id;
