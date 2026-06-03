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

-- name: GetMessage :one
SELECT * FROM message WHERE id = $1;

-- name: NextSeqForRun :one
SELECT COALESCE(MAX(seq), 0) + 1 AS next_seq
  FROM message
 WHERE task_run_id = $1;

-- name: ListMessagesByCardPaged :many
SELECT * FROM message
 WHERE task_card_id = $1
   AND (sqlc.narg(before_ts)::timestamptz IS NULL OR created_at < sqlc.narg(before_ts)::timestamptz)
 ORDER BY created_at DESC
 LIMIT sqlc.arg(lim)::int;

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

-- name: AppendPromotedAgent :exec
UPDATE message
   SET metadata = jsonb_set(
         metadata,
         '{promoted_agents}',
         COALESCE(metadata->'promoted_agents', '[]'::jsonb) || to_jsonb(sqlc.arg(agent_id)::text)
       )
 WHERE id = $1;

-- name: GetLastAssistantTextForRun :one
-- Returns the text of the run's last assistant_text message. Daemon agent
-- messages are stored as {"type": ev.Type, "payload": <stringified-json>}
-- (runner.go), so for an assistant_text row the human text lives at
-- (content->>'payload')::jsonb->>'text'. The type filter is required: a claude
-- turn usually ends with a `result`/`tool_result` agent row, so ordering by seq
-- without the filter returns the trailing frame, not the assistant's last text.
SELECT COALESCE((content->>'payload')::jsonb->>'text', '')::text AS text
  FROM message
 WHERE task_run_id = $1
   AND role = 'agent'
   AND content->>'type' = 'assistant_text'
 ORDER BY seq DESC NULLS LAST, created_at DESC
 LIMIT 1;
