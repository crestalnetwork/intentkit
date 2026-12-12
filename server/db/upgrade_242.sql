-- Finish the v2.42.0 schema before adopting it into Goose.
CREATE TABLE IF NOT EXISTS team_skills (
    id VARCHAR PRIMARY KEY,
    team_id VARCHAR NOT NULL,
    name VARCHAR NOT NULL,
    description VARCHAR NOT NULL,
    content TEXT NOT NULL,
    lead_enabled BOOLEAN NOT NULL DEFAULT false,
    created_by VARCHAR NOT NULL,
    updated_by VARCHAR NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS ix_team_skills_team_name
ON team_skills (team_id, name);
ALTER TABLE agents ADD COLUMN IF NOT EXISTS skills JSONB;
ALTER TABLE teams ADD COLUMN IF NOT EXISTS created_by VARCHAR;
CREATE INDEX IF NOT EXISTS ix_teams_created_by ON teams (created_by);
UPDATE teams t
SET created_by = m.user_id
FROM team_members m
WHERE t.created_by IS NULL
  AND m.team_id = t.id
  AND m.role = 'owner';
