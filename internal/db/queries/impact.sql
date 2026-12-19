-- Impact queries ([SPEC-impact-analysis-01], [ADR-0004]). The traversals are breadth-first:
-- each recursive row is one level (its distance, the nodes first reached at it, and every node
-- reached so far). A level adds only nodes not yet visited and the walk stops at the first empty
-- level, so it ends on cycles and runs at most one level per node; max_depth NULL is unlimited.

-- name: ImpactEdgeTypeIDs :many
SELECT id
FROM edge_types
ORDER BY id;

-- name: ImpactRoot :one
SELECT n.id, t.kind, n.type, n.name, n.owner, n.tags,
       n.attributes->>'lifecycle' AS lifecycle, n.attributes->>'criticality' AS criticality
FROM nodes n
JOIN node_types t ON t.id = n.type
WHERE n.environment = $1 AND n.id = $2;

-- name: ImpactDownstream :many
WITH RECURSIVE walk (distance, frontier, visited) AS (
    SELECT 0, ARRAY[sqlc.arg('root_id')::text], ARRAY[sqlc.arg('root_id')::text]
  UNION ALL
    SELECT w.distance + 1, step.ids, w.visited || step.ids
    FROM walk w
    CROSS JOIN LATERAL (
        SELECT array_agg(reached.id) AS ids
        FROM (
            SELECT e.to_id AS id
            FROM edges e
            WHERE e.environment = sqlc.arg('environment')::text
              AND e.from_id = ANY (w.frontier)
              AND e.type = ANY (sqlc.arg('edge_types')::text[])
            EXCEPT
            SELECT unnest(w.visited)
        ) reached
    ) step
    WHERE step.ids IS NOT NULL
      AND (sqlc.narg('max_depth')::integer IS NULL OR w.distance < sqlc.narg('max_depth')::integer)
)
SELECT n.id, t.kind, n.type, n.name, n.owner, n.tags, w.distance::integer AS distance,
       n.attributes->>'lifecycle' AS lifecycle, n.attributes->>'criticality' AS criticality
FROM walk w
CROSS JOIN LATERAL unnest(w.frontier) AS f (id)
JOIN nodes n ON n.environment = sqlc.arg('environment')::text AND n.id = f.id
JOIN node_types t ON t.id = n.type
WHERE w.distance > 0
ORDER BY w.distance, n.id;

-- name: ImpactUpstream :many
WITH RECURSIVE walk (distance, frontier, visited) AS (
    SELECT 0, ARRAY[sqlc.arg('root_id')::text], ARRAY[sqlc.arg('root_id')::text]
  UNION ALL
    SELECT w.distance + 1, step.ids, w.visited || step.ids
    FROM walk w
    CROSS JOIN LATERAL (
        SELECT array_agg(reached.id) AS ids
        FROM (
            SELECT e.from_id AS id
            FROM edges e
            WHERE e.environment = sqlc.arg('environment')::text
              AND e.to_id = ANY (w.frontier)
              AND e.type = ANY (sqlc.arg('edge_types')::text[])
            EXCEPT
            SELECT unnest(w.visited)
        ) reached
    ) step
    WHERE step.ids IS NOT NULL
      AND (sqlc.narg('max_depth')::integer IS NULL OR w.distance < sqlc.narg('max_depth')::integer)
)
SELECT n.id, t.kind, n.type, n.name, n.owner, n.tags, w.distance::integer AS distance,
       n.attributes->>'lifecycle' AS lifecycle, n.attributes->>'criticality' AS criticality
FROM walk w
CROSS JOIN LATERAL unnest(w.frontier) AS f (id)
JOIN nodes n ON n.environment = sqlc.arg('environment')::text AND n.id = f.id
JOIN node_types t ON t.id = n.type
WHERE w.distance > 0
ORDER BY w.distance, n.id;

-- name: ImpactEdges :many
-- The followed edges whose two ends are both in node_ids; the service keeps those within one side.
SELECT e.uid, e.type, e.from_id, e.to_id
FROM edges e
JOIN unnest(sqlc.arg('node_ids')::text[]) AS f (id) ON f.id = e.from_id
JOIN unnest(sqlc.arg('node_ids')::text[]) AS t (id) ON t.id = e.to_id
WHERE e.environment = sqlc.arg('environment')::text
  AND e.type = ANY (sqlc.arg('edge_types')::text[])
ORDER BY e.type, e.from_id, e.to_id;
