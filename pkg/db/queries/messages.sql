-- name: InsertUserMessage :one
INSERT INTO message (task_card_id, role, author_user_id, content, metadata)
VALUES ($1, 'user', $2, $3, $4) RETURNING *;

-- name: InsertSystemMessage :one
INSERT INTO message (task_card_id, role, content)
VALUES ($1, 'system', $2) RETURNING *;

-- name: InsertAgentMessage :one
INSERT INTO message (task_card_id, role, author_agent_id, content, task_run_id, seq)
VALUES ($1, 'agent', $2, $3, $4, $5)
ON CONFLICT (task_run_id, seq) WHERE task_run_id IS NOT NULL DO UPDATE
  SET id = message.id
RETURNING *;

-- name: ListMessagesByCard :many
SELECT * FROM message WHERE task_card_id = $1 ORDER BY created_at;

-- name: MarkMessageQueued :exec
UPDATE message
   SET metadata = jsonb_set(metadata, '{queued}', 'true')
 WHERE id = $1;

-- name: NextQueuedMessage :one
SELECT * FROM message
WHERE task_card_id = $1
  AND role = 'user'
  AND (metadata->>'queued')::boolean = true
ORDER BY created_at
LIMIT 1;

-- name: ClearMessageQueued :exec
UPDATE message
   SET metadata = metadata - 'queued'
 WHERE id = $1;
