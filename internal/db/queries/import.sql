-- name: ImportEnvironments :many
SELECT id
FROM environments
WHERE id = ANY(sqlc.arg('ids')::text[]);

-- name: ImportTeams :many
SELECT id
FROM teams
WHERE id = ANY(sqlc.arg('ids')::text[]);

-- name: ShareImportNodeTypes :many
SELECT id, kind, attributes_schema
FROM node_types
WHERE id = ANY(sqlc.arg('ids')::text[])
ORDER BY id
FOR SHARE;

-- name: ShareImportEdgeTypes :many
SELECT id, attributes_schema, allowed
FROM edge_types
WHERE id = ANY(sqlc.arg('ids')::text[])
ORDER BY id
FOR SHARE;

-- name: LockImportNodes :many
SELECT n.environment, n.id, t.kind, n.type, n.name, n.description, n.owner, n.attributes, n.tags,
       n.source, n.created_at, n.updated_at, n.version
FROM nodes n
JOIN node_types t ON t.id = n.type
WHERE (n.environment, n.id) IN (
    SELECT unnest(sqlc.arg('environments')::text[]), unnest(sqlc.arg('ids')::text[])
)
ORDER BY n.environment, n.id
FOR UPDATE OF n;

-- name: ShareImportNodes :many
SELECT n.environment, n.id, n.owner, t.kind
FROM nodes n
JOIN node_types t ON t.id = n.type
WHERE (n.environment, n.id) IN (
    SELECT unnest(sqlc.arg('environments')::text[]), unnest(sqlc.arg('ids')::text[])
)
ORDER BY n.environment, n.id
FOR SHARE OF n;

-- name: LockImportEdges :many
SELECT uid, environment, type, from_id, to_id, attributes, source, created_at, updated_at, version
FROM edges
WHERE (environment, type, from_id, to_id) IN (
    SELECT unnest(sqlc.arg('environments')::text[]), unnest(sqlc.arg('types')::text[]),
           unnest(sqlc.arg('from_ids')::text[]), unnest(sqlc.arg('to_ids')::text[])
)
ORDER BY uid
FOR UPDATE;
