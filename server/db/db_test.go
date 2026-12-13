package db_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/crestalnetwork/intentkit/server/db"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
)

func TestOpenDSNWaitsForPostgresUntilCanceled(t *testing.T) {
	// An empty socket directory simulates Postgres starting after the API.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	core, entries := observer.New(zap.WarnLevel)
	log := zap.New(core, zap.Hooks(func(e zapcore.Entry) error {
		if e.Message == "waiting for database" {
			cancel()
		}
		return nil
	}))
	_, err := db.OpenDSN(ctx, "host="+t.TempDir()+" dbname=postgres user=postgres sslmode=disable", 1, log)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, entries.FilterMessage("waiting for database").Len())
}

func TestMigrateFreshDatabase(t *testing.T) {
	gdb := testdb.New(t)
	var tables []string
	require.NoError(t, gdb.Raw(`SELECT tablename FROM pg_tables WHERE schemaname = 'public' ORDER BY 1`).Scan(&tables).Error)
	assert.Contains(t, tables, "agents")
	assert.Contains(t, tables, "chat_messages")
	assert.Contains(t, tables, "thread_messages")
	assert.Contains(t, tables, "thread_states")
	assert.NotContains(t, tables, "memories")

	// Idempotent: a second run applies nothing.
	require.NoError(t, db.Migrate(context.Background(), gdb))
}

func TestMigrateRejectsUnknownAlembicRevision(t *testing.T) {
	gdb, _ := testdb.NewWithDSN(t, false)
	require.NoError(t, gdb.Exec(`CREATE TABLE agents (id varchar primary key)`).Error)
	require.NoError(t, gdb.Exec(`CREATE TABLE alembic_version_intentkit (version_num varchar)`).Error)
	require.NoError(t, gdb.Exec(`INSERT INTO alembic_version_intentkit VALUES ('unsupported_revision')`).Error)
	err := db.Migrate(context.Background(), gdb)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported_revision")
}

func TestMigrateRejectsAmbiguousAlembicHeads(t *testing.T) {
	gdb, _ := testdb.NewWithDSN(t, false)
	baseline, err := os.ReadFile("baseline.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(baseline)).Error)
	require.NoError(t, gdb.Exec(`CREATE TABLE alembic_version_intentkit (version_num varchar PRIMARY KEY);
		INSERT INTO alembic_version_intentkit VALUES ('d4a8c1e6b2f9'), ('another_head')`).Error)
	require.ErrorContains(t, db.Migrate(t.Context(), gdb), "expected exactly one Alembic revision")
	assert.False(t, gdb.Migrator().HasTable("thread_states"))
}

// upSQL is the Up section of a migration file, to replay a data migration
// against rows inserted after the schema is in place.
func upSQL(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("migrations/" + name)
	require.NoError(t, err)
	up, _, ok := strings.Cut(string(b), "-- +goose Down")
	require.True(t, ok)
	return up
}

func TestTemplateSettingsMigration(t *testing.T) {
	gdb := testdb.New(t)
	require.NoError(t, gdb.Exec(`INSERT INTO templates (id, name, model, system_prompt, tools, toolsets, search_internet)
		VALUES ('tpl', 'Template', 'm', 'be helpful', '["x_tool"]', '["x"]', true)`).Error)
	// The older agent inherited its prompt from the template. The edited
	// agent was explicitly saved after the runtime tables were created.
	require.NoError(t, gdb.Exec(`INSERT INTO agents (id, template_id, name, model, system_prompt, toolsets, updated_at)
		VALUES ('inherited', 'tpl', 'Mine', 'old', 'masked edit', 'null', now() - interval '2 days'),
		       ('edited', 'tpl', NULL, 'm', 'my prompt', '[]', now())`).Error)
	require.NoError(t, gdb.Exec("UPDATE goose_db_version SET tstamp = now() - interval '1 day' WHERE version_id = 2").Error)
	// Upgrade a deployment that has already recorded the fee retirement at 15.
	require.NoError(t, gdb.Exec("DELETE FROM goose_db_version WHERE version_id >=16").Error)
	require.NoError(t, db.Migrate(t.Context(), gdb))

	type row struct {
		Name, Model, SystemPrompt, Toolsets string
		SearchInternet                      bool
	}
	var inherited, edited row
	q := `SELECT name, model, system_prompt, toolsets::text AS toolsets, search_internet FROM agents WHERE id = ?`
	require.NoError(t, gdb.Raw(q, "inherited").Scan(&inherited).Error)
	require.NoError(t, gdb.Raw(q, "edited").Scan(&edited).Error)
	assert.Equal(t, row{"Mine", "m", "be helpful", `["x"]`, true}, inherited, "the agent keeps its own name and inherits the template settings")
	assert.Equal(t, row{"Template", "m", "my prompt", `[]`, true}, edited, "values set since the cutover win")
}

func TestThreadStateBackfillMigration(t *testing.T) {
	gdb := testdb.New(t)
	require.NoError(t, gdb.Exec(`INSERT INTO thread_messages (agent_id, chat_id, message, created_at)
		VALUES ('a', 'orphan', '{}', now() - interval '100 days'), ('a', 'orphan', '{}', now() - interval '95 days'),
		       ('a', 'kept', '{}', now())`).Error)
	require.NoError(t, gdb.Exec(`INSERT INTO thread_states (agent_id, chat_id) VALUES ('a', 'kept')`).Error)
	require.NoError(t, gdb.Exec(upSQL(t, "00016_thread_state_backfill.sql")).Error)
	var days int
	require.NoError(t, gdb.Raw(`SELECT extract(day FROM now() - updated_at)::int FROM thread_states WHERE chat_id = 'orphan'`).Scan(&days).Error)
	assert.Equal(t, 95, days, "dated by the newest message, so the idle cleanup sees its real age")
	var n int64
	require.NoError(t, gdb.Raw(`SELECT count(*) FROM thread_states`).Scan(&n).Error)
	assert.EqualValues(t, 2, n)
}

func TestMigrateSingleConnection(t *testing.T) {
	gdb, _ := testdb.NewWithDSN(t, false)
	pool, err := gdb.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	require.NoError(t, db.Migrate(ctx, gdb))
}

func TestUpgradeCommunity242(t *testing.T) {
	gdb, _ := testdb.NewWithDSN(t, false)
	baseline, err := os.ReadFile("baseline.sql")
	require.NoError(t, err)
	require.NoError(t, gdb.Exec(string(baseline)).Error)
	require.NoError(t, gdb.Exec(`DROP TABLE team_skills;
        ALTER TABLE agents DROP COLUMN skills;
        ALTER TABLE teams DROP COLUMN created_by;
        CREATE TABLE alembic_version_intentkit (version_num varchar primary key);
        INSERT INTO alembic_version_intentkit VALUES ('b3f6a9c2d8e4');
        INSERT INTO teams(id,name) VALUES ('abc','example');
        INSERT INTO team_members(team_id,user_id,role) VALUES ('abc','owner1','owner');
        INSERT INTO agents(id,model,tools) VALUES ('old','fake','["erc20_get_balance","http_get"]');
        INSERT INTO templates(id,model,tools) VALUES ('tpl','fake','["http_get"]');`).Error)
	require.NoError(t, db.Migrate(t.Context(), gdb))
	var ok bool
	require.NoError(t, gdb.Raw(`SELECT created_by='owner1' AND (SELECT toolsets='["erc20"]'::jsonb FROM agents WHERE id='old') AND (SELECT toolsets='[]'::jsonb FROM templates WHERE id='tpl') FROM teams WHERE id='abc'`).Row().Scan(&ok))
	assert.True(t, ok)
	assert.True(t, gdb.Migrator().HasTable("team_skills"))
	assert.True(t, gdb.Migrator().HasColumn("agents", "skills"))
	require.NoError(t, gdb.Exec("UPDATE agents SET toolsets=NULL WHERE id='old'").Error)
	require.NoError(t, db.Migrate(t.Context(), gdb))
	require.NoError(t, gdb.Raw("SELECT toolsets IS NULL FROM agents WHERE id='old'").Row().Scan(&ok))
	assert.True(t, ok)
}

func TestRollingUpgradeFrom32(t *testing.T) {
	gdb := testdb.New(t)
	require.NoError(t, gdb.Exec(`DELETE FROM goose_db_version WHERE version_id>12;
        INSERT INTO agents (id,model,tools,toolsets) VALUES ('edited','fake','["erc20_get_balance"]','[]');`).Error)
	require.NoError(t, db.Migrate(t.Context(), gdb))
	// v3.2 must still be able to update both columns until rollout completes.
	require.NoError(t, gdb.Exec("UPDATE agents SET account_snapshot='{}',fee_percentage=0 WHERE id='edited'").Error)
	var sets string
	require.NoError(t, gdb.Raw("SELECT toolsets::text FROM agents WHERE id='edited'").Row().Scan(&sets))
	assert.Equal(t, "[]", sets)
}
