package db_test

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/db"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
)

func TestMigrateAgentFeesFromSupportedRevisions(t *testing.T) {
	for _, revision := range []string{"d4a8c1e6b2f9", "f4d9e82a71bc"} {
		t.Run(revision, func(t *testing.T) {
			gdb, _ := testdb.NewWithDSN(t, false)
			baseline, err := os.ReadFile("baseline.sql")
			require.NoError(t, err)
			require.NoError(t, gdb.Exec(string(baseline)).Error)
			require.NoError(t, gdb.Exec("CREATE TABLE IF NOT EXISTS alembic_version_intentkit (version_num varchar primary key)").Error)
			require.NoError(t, gdb.Exec("DELETE FROM alembic_version_intentkit").Error)
			require.NoError(t, gdb.Exec("INSERT INTO alembic_version_intentkit VALUES (?)", revision).Error)
			require.NoError(t, gdb.Exec(`INSERT INTO agents (id, model, fee_percentage, statistics) VALUES
				('old','fake',50,'{"balance":"12","net_income":"10","avg_action_cost":"1.50"}')`).Error)
			if revision == "f4d9e82a71bc" {
				require.NoError(t, gdb.Exec("ALTER TABLE agents DROP COLUMN fee_percentage, DROP COLUMN account_snapshot").Error)
			}
			require.NoError(t, db.Migrate(context.Background(), gdb))
			var valid bool
			require.NoError(t, gdb.Raw(`SELECT statistics = '{"avg_action_cost":"1.50"}'::jsonb FROM agents WHERE id='old'`).Row().Scan(&valid))
			assert.True(t, valid)
			assert.Equal(t, revision == "d4a8c1e6b2f9", gdb.Migrator().HasColumn("agents", "fee_percentage"))
			assert.Equal(t, revision == "d4a8c1e6b2f9", gdb.Migrator().HasColumn("agents", "account_snapshot"))
			assert.True(t, gdb.Migrator().HasColumn("credit_events", "fee_agent_amount"))
		})
	}
}
