-- The autonomous scheduler claims the due tasks by next_run_time every
-- minute on every instance.

-- +goose NO TRANSACTION

-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_autonomous_tasks_due ON autonomous_tasks (next_run_time) WHERE enabled;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS ix_autonomous_tasks_due;
