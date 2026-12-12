-- Materialize the template overlay that Python calculated when reading agents.
-- Goose recorded migration 2 when this database first acquired the Go runtime tables.
-- Preserve explicit edits and empty lists on rows saved since that deployment.
-- +goose Up
-- Edited since the cutover: what the team set stays; the gaps are filled.
-- First, before the statement below moves updated_at.
UPDATE agents a SET
    name = COALESCE(a.name, t.name),
    picture = COALESCE(a.picture, t.picture),
    description = COALESCE(a.description, t.description),
    reasoning_effort = COALESCE(a.reasoning_effort, t.reasoning_effort),
    system_prompt = COALESCE(a.system_prompt, t.system_prompt),
    tools = COALESCE(NULLIF(a.tools, 'null'::jsonb), t.tools),
    toolsets = COALESCE(NULLIF(a.toolsets, 'null'::jsonb), CASE WHEN NULLIF(a.tools, 'null'::jsonb) IS NULL THEN t.toolsets END),
    search_internet = COALESCE(a.search_internet, t.search_internet),
    enable_activity = COALESCE(a.enable_activity, t.enable_activity),
    enable_post = COALESCE(a.enable_post, t.enable_post),
    sub_agents = COALESCE(NULLIF(a.sub_agents, 'null'::jsonb), t.sub_agents),
    sub_agent_prompt = COALESCE(a.sub_agent_prompt, t.sub_agent_prompt),
    updated_at = now()
FROM templates t
WHERE a.template_id = t.id AND a.updated_at >= (SELECT tstamp FROM goose_db_version WHERE version_id = 2 AND is_applied ORDER BY id DESC LIMIT 1);

-- Untouched since the cutover: exactly what the Python service served.
UPDATE agents a SET
    name = COALESCE(a.name, t.name),
    picture = COALESCE(a.picture, t.picture),
    description = COALESCE(a.description, t.description),
    model = t.model,
    reasoning_effort = t.reasoning_effort,
    system_prompt = t.system_prompt,
    tools = t.tools,
    toolsets = t.toolsets,
    search_internet = t.search_internet,
    enable_activity = t.enable_activity,
    enable_post = t.enable_post,
    sub_agents = t.sub_agents,
    sub_agent_prompt = t.sub_agent_prompt,
    updated_at = now()
FROM templates t
WHERE a.template_id = t.id AND a.updated_at < (SELECT tstamp FROM goose_db_version WHERE version_id = 2 AND is_applied ORDER BY id DESC LIMIT 1);

-- +goose Down
SELECT 1;
