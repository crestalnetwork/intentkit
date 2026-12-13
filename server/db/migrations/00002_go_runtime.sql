-- +goose Up

-- Agents enable whole toolsets instead of individual tools.
ALTER TABLE agents ADD COLUMN IF NOT EXISTS toolsets JSONB;
ALTER TABLE templates ADD COLUMN IF NOT EXISTS toolsets JSONB;

-- Each thread row holds one fantasy.Message as JSON. Load a thread with an
-- indexed range scan and append each step. Compaction replaces earlier rows
-- with a summary.
CREATE TABLE IF NOT EXISTS thread_messages (
    id BIGSERIAL PRIMARY KEY,
    agent_id VARCHAR NOT NULL,
    chat_id VARCHAR NOT NULL,
    message JSONB NOT NULL,
    is_summary BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_thread_messages_thread ON thread_messages (agent_id, chat_id, id);

-- Per-thread runtime state.
CREATE TABLE IF NOT EXISTS thread_states (
    agent_id VARCHAR NOT NULL,
    chat_id VARCHAR NOT NULL,
    -- prompt tokens of the last model request (history size estimate)
    last_input_tokens INTEGER NOT NULL DEFAULT 0,
    last_request_at TIMESTAMPTZ,
    -- write_todos state, re-injected into the system prompt
    todos JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, chat_id)
);

-- +goose Down
DROP TABLE IF EXISTS thread_states;
DROP TABLE IF EXISTS thread_messages;
ALTER TABLE templates DROP COLUMN IF EXISTS toolsets;
ALTER TABLE agents DROP COLUMN IF EXISTS toolsets;
