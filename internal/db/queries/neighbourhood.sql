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

-- name: NeighbourhoodRoutes :many
-- Every routes_via edge of the environment with the kind of the node it leads to, for the network
-- paths of the focus node's calls edges ([SPEC-app-focus-view-02]).
SELECT e.from_id, e.to_id, t.kind AS to_kind
FROM edges e
JOIN nodes n ON n.environment = e.environment AND n.id = e.to_id
JOIN node_types t ON t.id = n.type
WHERE e.environment = sqlc.arg('environment')::text
  AND e.type = 'routes_via'
ORDER BY e.from_id, e.to_id;
