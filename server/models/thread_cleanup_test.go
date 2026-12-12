package models_test

import (
	"context"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
)

func TestCleanupIdleThreads(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	for _, chat := range []string{"old1", "old2", "fresh"} {
		require.NoError(t, models.AppendThread(ctx, db, "a", chat, fantasy.NewUserMessage("hi")))
		require.NoError(t, models.RecordRequest(ctx, db, "a", chat, 10, time.Now()))
	}
	require.NoError(t, db.Exec(`UPDATE thread_states SET updated_at = now() - interval '100 days' WHERE chat_id LIKE 'old%'`).Error)

	n, err := models.CleanupIdleThreads(ctx, db, time.Now().Add(-90*24*time.Hour), 1)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	var left []string
	require.NoError(t, db.Table("thread_messages").Distinct("chat_id").Pluck("chat_id", &left).Error)
	assert.Equal(t, []string{"fresh"}, left)
}

func TestEnsureBuiltinTeam(t *testing.T) {
	db := testdb.New(t)
	ctx := context.Background()
	require.NoError(t, models.EnsureBuiltinTeam(ctx, db, models.SystemID))
	require.NoError(t, models.EnsureBuiltinTeam(ctx, db, models.SystemID))
	role, err := models.MemberRole(ctx, db, models.SystemID, models.SystemID)
	require.NoError(t, err)
	assert.Equal(t, models.RoleOwner, role)
}
