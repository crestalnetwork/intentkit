-- Composite indexes for the credit ledger's keyset listings (account
-- events, agent fee income, account transactions). They replace the
-- single-column account indexes, which they cover.

-- +goose NO TRANSACTION

-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_credit_events_account_id_id ON credit_events (account_id, id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_credit_events_fee_agent_id ON credit_events (fee_agent_account, id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_credit_transactions_account_id ON credit_transactions (account_id, id);
DROP INDEX CONCURRENTLY IF EXISTS ix_credit_events_account_id;
DROP INDEX CONCURRENTLY IF EXISTS ix_credit_transactions_account;

-- +goose Down
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_credit_transactions_account ON credit_transactions (account_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_credit_events_account_id ON credit_events (account_id);
DROP INDEX CONCURRENTLY IF EXISTS ix_credit_transactions_account_id;
DROP INDEX CONCURRENTLY IF EXISTS ix_credit_events_fee_agent_id;
DROP INDEX CONCURRENTLY IF EXISTS ix_credit_events_account_id_id;
