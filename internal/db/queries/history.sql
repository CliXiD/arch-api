-- name: InsertChangeLog :exec
INSERT INTO change_log (actor, actor_name, actor_kind, source, entity, entity_key, action, before, after)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: NodeHistory :many
-- A node's rows and its edges' rows, newest first. Each branch matches one change_log index.
SELECT id, at, actor, actor_name, actor_kind, source, entity, entity_key, action, before, after
FROM change_log
WHERE ((entity = 'node' AND entity_key = sqlc.arg('environment')::text || '/' || sqlc.arg('node_id')::text)
       OR (entity = 'edge' AND coalesce(after, before) ->> 'environment' = sqlc.arg('environment')::text
           AND coalesce(after, before) ->> 'from' = sqlc.arg('node_id')::text)
       OR (entity = 'edge' AND coalesce(after, before) ->> 'environment' = sqlc.arg('environment')::text
           AND coalesce(after, before) ->> 'to' = sqlc.arg('node_id')::text))
  AND (sqlc.narg('actor')::text IS NULL OR actor = sqlc.narg('actor') OR actor_name = sqlc.narg('actor'))
  AND (sqlc.narg('source')::text IS NULL OR source = sqlc.narg('source'))
  AND (sqlc.narg('from_at')::timestamptz IS NULL OR at >= sqlc.narg('from_at'))
  AND (sqlc.narg('to_at')::timestamptz IS NULL OR at < sqlc.narg('to_at'))
  AND (NOT sqlc.arg('paged')::boolean
       OR (at, id) < (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::bigint))
ORDER BY at DESC, id DESC
LIMIT sqlc.arg('row_limit');

-- name: GlobalHistory :many
-- Every row matching the optional filters, newest first. Walks change_log_at_idx; the filters are
-- plain column predicates, so no function wraps at or id.
SELECT id, at, actor, actor_name, actor_kind, source, entity, entity_key, action, before, after
FROM change_log
WHERE (sqlc.narg('entity')::text IS NULL OR entity = sqlc.narg('entity'))
  AND (sqlc.narg('actor')::text IS NULL OR actor = sqlc.narg('actor') OR actor_name = sqlc.narg('actor'))
  AND (sqlc.narg('source')::text IS NULL OR source = sqlc.narg('source'))
  AND (sqlc.narg('from_at')::timestamptz IS NULL OR at >= sqlc.narg('from_at'))
  AND (sqlc.narg('to_at')::timestamptz IS NULL OR at < sqlc.narg('to_at'))
  AND (NOT sqlc.arg('paged')::boolean
       OR (at, id) < (sqlc.arg('cursor_at')::timestamptz, sqlc.arg('cursor_id')::bigint))
ORDER BY at DESC, id DESC
LIMIT sqlc.arg('row_limit');
