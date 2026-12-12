-- Indexes for team agent lists and per-agent content timelines (newest
-- first). The timeline indexes cover the old single-column ones.

-- +goose NO TRANSACTION

-- +goose Up
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_agents_team_live ON agents (team_id) WHERE archived_at IS NULL;
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_agent_activities_agent_created ON agent_activities (agent_id, created_at);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_agent_posts_agent_created ON agent_posts (agent_id, created_at);
DROP INDEX CONCURRENTLY IF EXISTS ix_agent_activities_agent_id;
DROP INDEX CONCURRENTLY IF EXISTS ix_agent_posts_agent_id;

-- +goose Down
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_agent_posts_agent_id ON agent_posts (agent_id);
CREATE INDEX CONCURRENTLY IF NOT EXISTS ix_agent_activities_agent_id ON agent_activities (agent_id);
DROP INDEX CONCURRENTLY IF EXISTS ix_agent_posts_agent_created;
DROP INDEX CONCURRENTLY IF EXISTS ix_agent_activities_agent_created;
DROP INDEX CONCURRENTLY IF EXISTS ix_agents_team_live;
