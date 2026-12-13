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

func TestThreadInputReturnsPriorState(t *testing.T) {
	db := testdb.New(t)
	ctx := t.Context()
	input := fantasy.NewUserMessage("initial turn")
	start, err := models.AppendThreadInput(ctx, db, "a", "chat", input)
	require.NoError(t, err)
	assert.Zero(t, start.LastInputTokens)
	assert.Nil(t, start.LastRequestAt)
	assert.False(t, start.Todos.Valid)
	at := time.Now().UTC().Truncate(time.Microsecond)
	todos := []models.TodoItem{{Content: "keep this task", Status: "pending"}}
	require.NoError(t, models.SaveTodos(ctx, db, "a", "chat", todos))
	require.NoError(t, models.RecordRequest(ctx, db, "a", "chat", 87, at,
		fantasy.NewUserMessage("step first"), fantasy.NewUserMessage("step second")))
	next, err := models.AppendThreadInput(ctx, db, "a", "chat", fantasy.NewUserMessage("next turn"))
	require.NoError(t, err)
	require.NotNil(t, next.LastRequestAt)
	assert.True(t, next.LastRequestAt.Equal(at))
	assert.EqualValues(t, 87, next.LastInputTokens)
	assert.Equal(t, todos, next.Todos.Data)
	messages, err := models.LoadThread(ctx, db, "a", "chat")
	require.NoError(t, err)
	require.Len(t, messages, 4)
	for i, want := range []string{"initial turn", "step first", "step second", "next turn"} {
		assert.Equal(t, want, messages[i].Message.Content[0].(fantasy.TextPart).Text)
	}
	other, err := models.AppendThreadInput(ctx, db, "b", "chat", input)
	require.NoError(t, err)
	assert.Zero(t, other.LastInputTokens)
	assert.False(t, other.Todos.Valid)
}

func TestThreadStepIsAtomic(t *testing.T) {
	db := testdb.New(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	require.NoError(t, models.RecordRequest(ctx, db, "a", "chat", 10, at))
	require.NoError(t, db.Exec("ALTER TABLE thread_messages ADD CONSTRAINT test_reject CHECK (message::text NOT LIKE '%reject%')").Error)
	err := models.RecordRequest(ctx, db, "a", "chat", 50, at.Add(time.Hour),
		fantasy.NewUserMessage("would have been first"), fantasy.NewUserMessage("reject"))
	require.Error(t, err)
	state, err := models.GetThreadState(ctx, db, "a", "chat")
	require.NoError(t, err)
	assert.EqualValues(t, 10, state.LastInputTokens)
	require.NotNil(t, state.LastRequestAt)
	assert.True(t, state.LastRequestAt.Equal(at))

	require.NoError(t, db.Exec("ALTER TABLE thread_states ADD CONSTRAINT test_tokens CHECK (last_input_tokens < 100)").Error)
	err = models.RecordRequest(ctx, db, "a", "chat", 101, at.Add(time.Hour), fantasy.NewUserMessage("also rolled back"))
	require.Error(t, err)
	messages, err := models.LoadThread(ctx, db, "a", "chat")
	require.NoError(t, err)
	assert.Empty(t, messages)
}

func TestReplaceThreadResetsSizeAtomically(t *testing.T) {
	db := testdb.New(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	todos := []models.TodoItem{{Content: "after compaction", Status: "pending"}}
	require.NoError(t, models.SaveTodos(ctx, db, "a", "chat", todos))
	require.NoError(t, models.RecordRequest(ctx, db, "a", "chat", 900, at, fantasy.NewUserMessage("original")))
	require.NoError(t, models.RecordRequest(ctx, db, "b", "chat", 17, at))
	require.NoError(t, db.Exec("ALTER TABLE thread_messages ADD CONSTRAINT test_summary CHECK (message::text NOT LIKE '%reject%')").Error)
	replace := func(text string) error {
		return models.ReplaceThread(ctx, db, "a", "chat", []models.StoredMessage{
			{IsSummary: true, Message: fantasy.NewUserMessage(text)},
		})
	}
	check := func(text string, tokens int64, summary bool) {
		t.Helper()
		messages, err := models.LoadThread(ctx, db, "a", "chat")
		require.NoError(t, err)
		require.Len(t, messages, 1)
		assert.Equal(t, text, messages[0].Message.Content[0].(fantasy.TextPart).Text)
		assert.Equal(t, summary, messages[0].IsSummary)
		state, err := models.GetThreadState(ctx, db, "a", "chat")
		require.NoError(t, err)
		assert.Equal(t, tokens, state.LastInputTokens)
		assert.Equal(t, todos, state.Todos.Data)
		require.NotNil(t, state.LastRequestAt)
		assert.True(t, at.Equal(*state.LastRequestAt))
	}
	require.Error(t, replace("reject"))
	check("original", 900, false)
	require.NoError(t, replace("short"))
	check("short", 0, true)
	other, err := models.GetThreadState(ctx, db, "b", "chat")
	require.NoError(t, err)
	assert.EqualValues(t, 17, other.LastInputTokens)
}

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
