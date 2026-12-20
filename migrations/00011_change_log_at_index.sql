-- The global audit query ([SPEC-admin-06]): every change_log row, newest first by (at, id), with
-- optional filters. This index lets that order walk an index instead of sorting the whole table.
-- Additive only: no column, grant, trigger or row changes.
-- +goose Up
CREATE INDEX change_log_at_idx ON change_log (at DESC, id DESC);
-- +goose Down
DROP INDEX change_log_at_idx;
