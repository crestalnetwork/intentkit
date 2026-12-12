-- A team's own LLM provider keys (BYOK): the team's agents can run catalog
-- models on them. One key per team and provider.

-- +goose Up
CREATE TABLE IF NOT EXISTS team_llm_keys (
    team_id    VARCHAR NOT NULL,
    provider   VARCHAR NOT NULL,
    api_key    VARCHAR NOT NULL,
    updated_by VARCHAR NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (team_id, provider)
);

-- +goose Down
DROP TABLE IF EXISTS team_llm_keys;
