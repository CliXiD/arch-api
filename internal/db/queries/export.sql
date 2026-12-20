-- name: ExportNodes :many
SELECT id, type, name, description, owner, tags, attributes
FROM nodes
WHERE environment = sqlc.arg('environment')
  AND (sqlc.narg('owner')::text IS NULL OR owner = sqlc.narg('owner'));

-- name: ExportEdges :many
SELECT n.owner, e.type, e.from_id, e.to_id, e.attributes
FROM edges e
JOIN nodes n ON n.environment = e.environment AND n.id = e.from_id
WHERE e.environment = sqlc.arg('environment')
  AND (sqlc.narg('owner')::text IS NULL OR n.owner = sqlc.narg('owner'));
