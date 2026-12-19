-- Change requests ([SPEC-change-management-01] to -06, -12; [ADR-0017]): the CR, its targets and the
-- impact snapshots frozen at each submit. Targets and the environment are text without foreign
-- keys, so a later delete in the model never breaks a CR. Snapshot rows are never updated or
-- deleted; the latest one is the CR's snapshot. change_log gets the `change_request` entity and an
-- index for the drift check (node and edge rows of one environment after a time).
-- +goose Up
CREATE TABLE change_requests (
    id                  bigserial PRIMARY KEY,
    provider            text NOT NULL DEFAULT 'internal' CHECK (provider IN ('internal')),
    external_ref        text NULL,
    external_url        text NULL,
    change_type         text NOT NULL DEFAULT 'normal' CHECK (change_type IN ('normal')),
    status              text NOT NULL DEFAULT 'draft' CHECK (status IN (
        'draft', 'submitted', 'approved', 'rejected', 'implemented', 'failed', 'closed', 'cancelled')),
    title               text NOT NULL,
    description         text NOT NULL,
    environment         text NOT NULL,
    planned_start       timestamptz NOT NULL,
    planned_end         timestamptz NOT NULL,
    implementation_plan text NOT NULL,
    rollback_plan       text NOT NULL,
    requester           text NOT NULL,
    requester_name      text NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now(),
    submitted_at        timestamptz NULL,
    version             integer NOT NULL DEFAULT 1 CHECK (version >= 1),
    CHECK (planned_end > planned_start)
);

CREATE INDEX change_requests_planned_start_idx ON change_requests (planned_start DESC, id DESC);

CREATE TABLE cr_targets (
    cr_id       bigint NOT NULL REFERENCES change_requests,
    environment text NOT NULL,
    node_id     text NOT NULL,
    PRIMARY KEY (cr_id, node_id)
);

CREATE INDEX cr_targets_node_idx ON cr_targets (environment, node_id);

CREATE TABLE cr_impact_snapshots (
    id       bigserial PRIMARY KEY,
    cr_id    bigint NOT NULL REFERENCES change_requests,
    taken_at timestamptz NOT NULL,
    payload  jsonb NOT NULL
);

CREATE INDEX cr_impact_snapshots_cr_idx ON cr_impact_snapshots (cr_id, taken_at DESC, id DESC);

ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check,
    ADD CONSTRAINT change_log_entity_check CHECK (entity IN ('node', 'edge', 'type', 'team', 'environment', 'change_request'));

CREATE INDEX change_log_model_env_idx ON change_log ((coalesce(after, before) ->> 'environment'), at DESC)
    WHERE entity IN ('node', 'edge');

GRANT SELECT, INSERT, UPDATE ON change_requests TO arch_app;
GRANT SELECT, INSERT, DELETE ON cr_targets TO arch_app;
GRANT SELECT, INSERT ON cr_impact_snapshots TO arch_app;
GRANT USAGE, SELECT ON SEQUENCE change_requests_id_seq, cr_impact_snapshots_id_seq TO arch_app;

-- +goose Down
-- Fails once any `change_request` row exists: change_log rows can't be changed, so there is no
-- clean way back.
REVOKE USAGE, SELECT ON SEQUENCE change_requests_id_seq, cr_impact_snapshots_id_seq FROM arch_app;
REVOKE SELECT, INSERT ON cr_impact_snapshots FROM arch_app;
REVOKE SELECT, INSERT, DELETE ON cr_targets FROM arch_app;
REVOKE SELECT, INSERT, UPDATE ON change_requests FROM arch_app;
DROP INDEX change_log_model_env_idx;
ALTER TABLE change_log DROP CONSTRAINT change_log_entity_check,
    ADD CONSTRAINT change_log_entity_check CHECK (entity IN ('node', 'edge', 'type', 'team', 'environment'));
DROP TABLE cr_impact_snapshots;
DROP TABLE cr_targets;
DROP TABLE change_requests;
