-- The Telegram channel lists agents with their own bot every few seconds
-- on every instance; a partial covering index answers it from the index.

-- +goose NO TRANSACTION

-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_agents_telegram_bots ON agents (id) INCLUDE (telegram_config)
    WHERE telegram_entrypoint_enabled AND archived_at IS NULL;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS ix_agents_telegram_bots;
