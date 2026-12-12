-- +goose Up

-- Agents enable whole toolsets instead of individual tools.
ALTER TABLE agents ADD COLUMN IF NOT EXISTS toolsets JSONB;
ALTER TABLE templates ADD COLUMN IF NOT EXISTS toolsets JSONB;

-- Model context of a conversation thread, replacing the LangGraph
-- checkpoints. Append-only: each row is one fantasy.Message (JSON). A
-- compaction inserts a summary row and deletes the rows it replaces, so a
-- thread is loaded with one indexed range scan and a step appends instead of
-- rewriting the whole history.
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
