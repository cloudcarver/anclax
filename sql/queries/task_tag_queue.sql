-- name: SetTaskTagQueueLimit :exec
INSERT INTO anclax.task_tag_queue_limits(tag, max_outstanding) VALUES ($1, $2)
ON CONFLICT (tag) DO UPDATE SET max_outstanding = EXCLUDED.max_outstanding;

-- name: RemoveTaskTagQueueLimit :exec
DELETE FROM anclax.task_tag_queue_limits WHERE tag = $1;

-- name: GetTaskTagQueueUsage :one
SELECT tag, max_outstanding, in_use FROM anclax.task_tag_queue_usage WHERE tag = $1;

-- name: ListTaskTagQueueLimits :many
SELECT tag, max_outstanding, in_use FROM anclax.task_tag_queue_usage
WHERE tag > sqlc.arg(after_tag)::text ORDER BY tag LIMIT sqlc.arg(page_size)::int;
