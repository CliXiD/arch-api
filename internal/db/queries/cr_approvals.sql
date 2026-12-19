-- CR approvals ([SPEC-change-management-07] to -09): the approvers a submitted CR requires and the
-- current decision of each. Written by the internal change provider only.

-- name: InsertRequiredApprovals :exec
-- The CAB and each of teams.
INSERT INTO cr_required_approvals (cr_id, approver_kind, team_id)
SELECT sqlc.arg('cr_id')::bigint, 'cab', NULL::text
UNION ALL
SELECT sqlc.arg('cr_id')::bigint, 'team', unnest(sqlc.arg('teams')::text[]);

-- name: DeleteRequiredApprovals :exec
DELETE FROM cr_required_approvals
WHERE cr_id = $1;

-- name: DeleteDecisions :exec
DELETE FROM cr_decisions
WHERE cr_id = $1;

-- name: RequiredApprovals :many
-- The required approvers of a CR with their decision, if any: the CAB first, then teams by id.
SELECT r.approver_kind, r.team_id, d.decision, d.conditions, d.reason, d.decided_by, d.decided_by_name, d.decided_at
FROM cr_required_approvals r
LEFT JOIN cr_decisions d
       ON d.cr_id = r.cr_id AND d.approver_kind = r.approver_kind AND coalesce(d.team_id, '') = coalesce(r.team_id, '')
WHERE r.cr_id = $1
ORDER BY r.approver_kind = 'team', r.team_id;

-- name: UpsertDecision :one
-- Records an approver's decision, replacing the one it had.
INSERT INTO cr_decisions (cr_id, approver_kind, team_id, decision, conditions, reason, decided_by, decided_by_name, decided_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())
ON CONFLICT (cr_id, approver_kind, coalesce(team_id, ''))
    DO UPDATE SET decision = excluded.decision, conditions = excluded.conditions, reason = excluded.reason,
                  decided_by = excluded.decided_by, decided_by_name = excluded.decided_by_name,
                  decided_at = excluded.decided_at
RETURNING *;
