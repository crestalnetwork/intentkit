-- Chat log indexes for the hot read paths: paging a thread by id (newest
-- first) and an execution's replies to its trigger message. They cover
-- the old (agent_id, chat_id) and (chat_id) indexes.

-- +goose NO TRANSACTION

-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_chat_messages_agent_chat_id ON chat_messages (agent_id, chat_id, id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_chat_messages_chat_reply ON chat_messages (chat_id, reply_to);
DROP INDEX CONCURRENTLY IF EXISTS ix_chat_messages_agent_id_chat_id;
DROP INDEX CONCURRENTLY IF EXISTS ix_chat_messages_chat_id;

-- +goose Down
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_chat_messages_chat_id ON chat_messages (chat_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_chat_messages_agent_id_chat_id ON chat_messages (agent_id, chat_id);
DROP INDEX CONCURRENTLY IF EXISTS ix_chat_messages_chat_reply;
DROP INDEX CONCURRENTLY IF EXISTS ix_chat_messages_agent_chat_id;
