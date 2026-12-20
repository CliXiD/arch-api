-- The global audit query ([SPEC-admin-06]): every change_log row, newest first by (at, id), with
-- optional filters. This index lets that order walk an index instead of sorting the whole table.
-- Additive only: no column, grant, trigger or row changes. Built CONCURRENTLY so writes to
-- change_log are not blocked while it builds; CONCURRENTLY cannot run inside a transaction.
-- +goose NO TRANSACTION
-- +goose Up
CREATE INDEX CONCURRENTLY change_log_at_idx ON change_log (at DESC, id DESC);
-- +goose Down
DROP INDEX CONCURRENTLY change_log_at_idx;
