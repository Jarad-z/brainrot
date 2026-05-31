-- name: CreateTaskCard :one
INSERT INTO task_card (project_id, title, summary, sort_order, created_by)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetTaskCard :one
SELECT * FROM task_card WHERE id = $1;

-- name: ListTaskCardsByProject :many
SELECT t.*,
       EXISTS (
         SELECT 1 FROM agent_task_queue q
         WHERE q.task_card_id = t.id
           AND q.status IN ('pending','claimed','running','awaiting_approval')
       ) AS busy,
       COALESCE((
         SELECT array_agg(agent_id)
           FROM (
             SELECT DISTINCT q.agent_id
               FROM agent_task_queue q
              WHERE q.task_card_id = t.id
           ) d
       ), ARRAY[]::uuid[]) AS agents
FROM task_card t
WHERE t.project_id = $1
ORDER BY t.sort_order, t.created_at;

-- name: UpdateTaskCardStatus :exec
UPDATE task_card
   SET status = $2,
       done_at = CASE WHEN $2 = 'done' THEN now() ELSE NULL END,
       updated_at = now()
 WHERE id = $1;

-- name: UpdateTaskCardMeta :exec
UPDATE task_card
   SET title = COALESCE(sqlc.narg('title')::text, title),
       summary = COALESCE(sqlc.narg('summary')::text, summary),
       sort_order = COALESCE(sqlc.narg('sort_order')::double precision, sort_order),
       updated_at = now()
 WHERE id = $1;

-- name: DeleteTaskCard :exec
DELETE FROM task_card WHERE id = $1;

-- name: GetMainCardByProject :one
SELECT * FROM task_card
 WHERE project_id = $1 AND kind = 'main'
 LIMIT 1;

-- name: CreateMainCard :one
INSERT INTO task_card (project_id, title, summary, sort_order, created_by, kind)
VALUES ($1, $2, $3, $4, $5, 'main') RETURNING *;

-- name: SetMainCardManager :one
UPDATE task_card
   SET manager_agent_id = $2, updated_at = now()
 WHERE id = $1 RETURNING *;

-- name: SetTaskAutoCallback :exec
UPDATE task_card
   SET auto_callback = $2, updated_at = now()
 WHERE id = $1;
