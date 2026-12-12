-- Polymarket CLOB credentials are now stored encrypted. The plaintext ones
-- stored before are a cache: drop them, and each wallet derives (and
-- stores, encrypted) its credentials again on next use.

-- +goose Up
DELETE FROM agent_tool_data WHERE tool = 'polymarket' AND key LIKE 'api_creds:%';

-- +goose Down
SELECT 1;
