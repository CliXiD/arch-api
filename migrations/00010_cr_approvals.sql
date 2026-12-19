-- CR approvals ([SPEC-change-management-07] to -09): the approvers a submitted CR requires (the CAB
-- and the impacted teams) and the current decision of each. team_id is text without a foreign key,
-- like cr_targets, so deleting a team never fails on a CR. change_requests.requester_teams holds
-- the requester's `teams` claim, which excludes those teams from the required ones; NULL (CRs
-- created before this migration) excludes none. CRs already submitted get a CAB approval so they
-- can still be decided; their teams are computed when they are resubmitted.
-- +goose Up
CREATE TABLE cr_required_approvals (
    cr_id         bigint NOT NULL REFERENCES change_requests,
    approver_kind text NOT NULL CHECK (approver_kind IN ('cab', 'team')),
    team_id       text NULL,
    CHECK ((approver_kind = 'cab') = (team_id IS NULL))
);

CREATE UNIQUE INDEX cr_required_approvals_approver_idx ON cr_required_approvals (cr_id, approver_kind, coalesce(team_id, ''));

CREATE TABLE cr_decisions (
    cr_id           bigint NOT NULL REFERENCES change_requests,
    approver_kind   text NOT NULL CHECK (approver_kind IN ('cab', 'team')),
    team_id         text NULL,
    decision        text NOT NULL CHECK (decision IN ('approve', 'approve_with_conditions', 'reject')),
    conditions      jsonb NOT NULL DEFAULT '[]',
    reason          text NULL,
    decided_by      text NOT NULL,
    decided_by_name text NOT NULL,
    decided_at      timestamptz NOT NULL DEFAULT now(),
    CHECK ((approver_kind = 'cab') = (team_id IS NULL))
);

CREATE UNIQUE INDEX cr_decisions_approver_idx ON cr_decisions (cr_id, approver_kind, coalesce(team_id, ''));

ALTER TABLE change_requests ADD COLUMN requester_teams text[] NULL;

INSERT INTO cr_required_approvals (cr_id, approver_kind, team_id)
SELECT id, 'cab', NULL
FROM change_requests
WHERE status = 'submitted';

GRANT SELECT, INSERT, UPDATE, DELETE ON cr_required_approvals, cr_decisions TO arch_app;

-- +goose Down
REVOKE SELECT, INSERT, UPDATE, DELETE ON cr_required_approvals, cr_decisions FROM arch_app;
ALTER TABLE change_requests DROP COLUMN requester_teams;
DROP TABLE cr_decisions;
DROP TABLE cr_required_approvals;
