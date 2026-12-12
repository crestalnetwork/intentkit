-- Claims of periodic maintenance jobs: each instance computes the same
-- schedule slots and the first to advance last_slot runs the slot.

-- +goose Up
CREATE TABLE IF NOT EXISTS scheduled_jobs (
    name       TEXT PRIMARY KEY,
    last_slot  TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS scheduled_jobs;
