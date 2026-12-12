-- Bind tokens (team_channels.config.bind_token) are now stored encrypted,
-- so lookups match their SHA-256 instead. Existing tokens get the hash
-- here, before the encryption sweep seals them; their links keep working.

-- +goose Up
UPDATE team_channels
SET config = config || jsonb_build_object('bind_token_sha256', encode(sha256(convert_to(config->>'bind_token', 'UTF8')), 'hex'))
WHERE jsonb_typeof(config) = 'object' AND config->>'bind_token' <> '' AND config->>'bind_token' NOT LIKE 'enc:%'
    AND config->>'bind_token_sha256' IS NULL;

-- +goose Down
UPDATE team_channels SET config = config - 'bind_token_sha256' WHERE jsonb_typeof(config) = 'object';
