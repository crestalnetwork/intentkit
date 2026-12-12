-- Threads whose first run failed before any model request have messages but
-- no state row, so the idle cleanup (which walks thread_states) never
-- reached them. Each gets a state row dated by its newest message.

-- +goose Up
INSERT INTO thread_states (agent_id, chat_id, created_at, updated_at)
SELECT m.agent_id, m.chat_id, min(m.created_at), max(m.created_at)
FROM thread_messages m
WHERE NOT EXISTS (SELECT 1 FROM thread_states s WHERE s.agent_id = m.agent_id AND s.chat_id = m.chat_id)
GROUP BY m.agent_id, m.chat_id
ON CONFLICT DO NOTHING;

-- +goose Down
SELECT 1;
