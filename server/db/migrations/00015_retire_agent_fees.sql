-- +goose Up
-- Existing credit accounts, events and transfers are the historical ledger.
-- v3.2.0 replicas still write fee_percentage and account_snapshot during
-- rolling upgrades. Leave both columns in place through the rollback window.
UPDATE agents
SET statistics = statistics - ARRAY['account_id', 'balance', 'total_income', 'net_income',
    'permanent_income', 'permanent_profit', 'last_24h_income', 'last_24h_permanent_income']
WHERE statistics ?| ARRAY['account_id', 'balance', 'total_income', 'net_income',
    'permanent_income', 'permanent_profit', 'last_24h_income', 'last_24h_permanent_income'];

-- +goose Down
SELECT 1;
