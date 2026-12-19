-- Change requests ([SPEC-change-management-01] to -06). Targets are (environment, node id) text:
-- no foreign key to nodes, so a target's owner is read from nodes when needed.

-- name: InsertChangeRequest :one
INSERT INTO change_requests (provider, external_ref, title, description, environment, planned_start, planned_end,
                             implementation_plan, rollback_plan, requester, requester_name, requester_teams)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: GetChangeRequest :one
SELECT *
FROM change_requests
WHERE id = $1;

-- name: LockChangeRequest :one
SELECT *
FROM change_requests
WHERE id = $1
FOR UPDATE;

-- name: UpdateChangeRequest :one
UPDATE change_requests
SET external_ref = $2, title = $3, description = $4, environment = $5, planned_start = $6, planned_end = $7,
    implementation_plan = $8, rollback_plan = $9, version = version + 1, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: SetRequesterTeams :exec
-- Refreshes the requester's teams; not a change of the CR (no version bump).
UPDATE change_requests
SET requester_teams = $2
WHERE id = $1;

-- name: UpdateChangeRequestStatus :one
UPDATE change_requests
SET status = $2, submitted_at = $3, version = version + 1, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: DeleteChangeRequestTargets :exec
DELETE FROM cr_targets
WHERE cr_id = $1;

-- name: InsertChangeRequestTargets :exec
INSERT INTO cr_targets (cr_id, environment, node_id)
SELECT sqlc.arg('cr_id'), sqlc.arg('environment')::text, unnest(sqlc.arg('node_ids')::text[]);

-- name: ChangeRequestTargets :many
-- The targets of the given CRs, ordered by (CR, node id).
SELECT cr_id, node_id
FROM cr_targets
WHERE cr_id = ANY (sqlc.arg('cr_ids')::bigint[])
ORDER BY cr_id, node_id;

-- name: TargetOwners :many
-- The owner of each of node_ids that exists in the environment; a deleted target has no row.
SELECT id, owner
FROM nodes
WHERE environment = sqlc.arg('environment')::text AND id = ANY (sqlc.arg('node_ids')::text[]);

-- name: ListChangeRequests :many
SELECT c.*
FROM change_requests c
WHERE (sqlc.narg('status')::text IS NULL OR c.status = sqlc.narg('status'))
  AND (sqlc.narg('environment')::text IS NULL OR c.environment = sqlc.narg('environment'))
  AND (sqlc.narg('team')::text IS NULL OR EXISTS (
        SELECT 1
        FROM cr_targets t
        JOIN nodes n ON n.environment = c.environment AND n.id = t.node_id
        WHERE t.cr_id = c.id AND n.owner = sqlc.narg('team')))
  AND (NOT sqlc.arg('awaiting')::boolean OR (
        c.status = 'submitted' AND c.requester <> sqlc.arg('awaiting_subject')::text AND (
            (sqlc.arg('awaiting_cab')::boolean AND NOT EXISTS (
                SELECT 1
                FROM cr_decisions d
                WHERE d.cr_id = c.id AND d.approver_kind = 'cab'))
            OR (sqlc.arg('awaiting_editor')::boolean AND EXISTS (
                SELECT 1
                FROM cr_required_approvals r
                WHERE r.cr_id = c.id AND r.approver_kind = 'team'
                  AND r.team_id = ANY (sqlc.arg('awaiting_teams')::text[])
                  AND NOT EXISTS (
                      SELECT 1
                      FROM cr_decisions d
                      WHERE d.cr_id = c.id AND d.approver_kind = 'team' AND d.team_id = r.team_id))))))
  AND (NOT sqlc.arg('after')::boolean
       OR (c.planned_start, c.id) < (sqlc.arg('after_planned_start')::timestamptz, sqlc.arg('after_id')::bigint))
ORDER BY c.planned_start DESC, c.id DESC
LIMIT sqlc.arg('row_limit');

-- name: InsertImpactSnapshot :one
INSERT INTO cr_impact_snapshots (cr_id, taken_at, payload)
VALUES ($1, now(), $2)
RETURNING taken_at;

-- name: LatestImpactSnapshot :one
SELECT taken_at, payload
FROM cr_impact_snapshots
WHERE cr_id = $1
ORDER BY taken_at DESC, id DESC
LIMIT 1;

-- name: ModelChangedSince :one
-- Whether a node or edge of the environment changed after the time: the drift of a snapshot.
SELECT EXISTS (
    SELECT 1
    FROM change_log
    WHERE entity IN ('node', 'edge')
      AND coalesce(after, before) ->> 'environment' = sqlc.arg('environment')::text
      AND at > sqlc.arg('since')::timestamptz
);

-- name: ChangeRequestLog :many
-- The CR's change_log rows, oldest first: its timeline and condition acknowledgements are read from
-- them. Served by change_log_entity_idx.
SELECT id, at, actor, actor_name, action, before, after
FROM change_log
WHERE entity = 'change_request' AND entity_key = $1
ORDER BY at, id;
