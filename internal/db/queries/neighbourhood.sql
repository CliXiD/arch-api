-- Neighbourhood queries ([SPEC-app-focus-view-01]). The traversals reuse ImpactUpstream and
-- ImpactDownstream with every edge type.

-- name: NeighbourhoodEdges :many
-- Every edge whose two ends are both in node_ids, of any type.
SELECT e.uid, e.environment, e.type, e.from_id, e.to_id, e.attributes, e.source, e.created_at, e.updated_at, e.version
FROM edges e
JOIN unnest(sqlc.arg('node_ids')::text[]) AS f (id) ON f.id = e.from_id
JOIN unnest(sqlc.arg('node_ids')::text[]) AS t (id) ON t.id = e.to_id
WHERE e.environment = sqlc.arg('environment')::text
ORDER BY e.type, e.from_id, e.to_id;
