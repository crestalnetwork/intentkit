-- Model calls the teams' agents make on the teams' own keys (BYOK). They
-- cost no credits, so no credit event records them; the usage page reads
-- them here. One row per model call (its chat message id).

-- +goose Up
CREATE TABLE IF NOT EXISTS byok_usage (
    message_id          VARCHAR PRIMARY KEY,
    team_id             VARCHAR NOT NULL,
    agent_id            VARCHAR NOT NULL,
    provider            VARCHAR NOT NULL,
    model               VARCHAR NOT NULL,
    input_tokens        BIGINT NOT NULL,
    cached_input_tokens BIGINT NOT NULL,
    output_tokens       BIGINT NOT NULL,
    cost_usd            NUMERIC NOT NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- Covers the usage page's per-model sums.
CREATE INDEX IF NOT EXISTS ix_byok_usage_team_created ON byok_usage (team_id, created_at)
    INCLUDE (provider, model, input_tokens, cached_input_tokens, output_tokens, cost_usd);

-- +goose Down
DROP TABLE IF EXISTS byok_usage;
