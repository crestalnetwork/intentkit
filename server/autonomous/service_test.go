package autonomous

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
)

func TestAddDefaultsAndValidation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	task := f.add(t, TaskInput{Name: "Digest", Cron: "*/5 * * * *", Prompt: "summarize"})
	assert.Len(t, task.ID, 20)
	assert.Equal(t, "t1", task.TeamID)
	assert.Equal(t, "u1", *task.CreatedBy)
	assert.Equal(t, "Digest", *task.Name)
	assert.Nil(t, task.Description)
	assert.Nil(t, task.TargetAgentID, "lead-orchestrated")
	assert.True(t, task.Enabled)
	assert.Equal(t, models.TaskStatusWaiting, *task.Status)
	require.NotNil(t, task.NextRunTime)
	assert.Zero(t, task.NextRunTime.Second())
	assert.True(t, task.NextRunTime.After(time.Now()))
	assert.False(t, task.CreatedAt.IsZero(), "database timestamps are returned")
	assert.Equal(t, models.AutonomousChatPrefix+task.ID, task.ChatID())

	off := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "p", Enabled: new(false), TargetAgentID: "a1"})
	assert.False(t, off.Enabled)
	assert.Nil(t, off.Status)
	assert.Nil(t, off.NextRunTime)
	assert.Equal(t, "a1", *off.TargetAgentID)

	for _, target := range []string{"archived", "foreign", "missing"} {
		_, err := Add(ctx, f.env, "t1", "u1", TaskInput{Cron: "0 9 * * *", Prompt: "p", TargetAgentID: target})
		apiErr(t, err, http.StatusBadRequest, "InvalidTargetAgent")
	}
	_, err := Add(ctx, f.env, "t1", "u1", TaskInput{Cron: "* * * * *", Prompt: "p"})
	apiErr(t, err, http.StatusBadRequest, "InvalidAutonomousInterval")
	_, err = Add(ctx, f.env, "t1", "u1", TaskInput{Cron: "0 9 * * *"})
	apiErr(t, err, http.StatusUnprocessableEntity, "ValidationError")
	_, err = Add(ctx, f.env, "t1", "u1", TaskInput{Cron: "0 9 * * *", Prompt: "p", Name: strings.Repeat("名", 51)})
	apiErr(t, err, http.StatusUnprocessableEntity, "ValidationError")
	_, err = Add(ctx, f.env, "t1", "u1", TaskInput{Cron: "0 9 * * *", Prompt: strings.Repeat("x", MaxPromptLength+1)})
	apiErr(t, err, http.StatusUnprocessableEntity, "ValidationError")
	_, err = Add(ctx, f.env, "t1", "u1", TaskInput{Cron: "0 9 * * *", Prompt: "p", Name: strings.Repeat("名", 50)})
	assert.NoError(t, err, "limits count characters")
}

func TestGetListScopedToTeam(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	first := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "one"})
	second := f.add(t, TaskInput{Cron: "0 10 * * *", Prompt: "two"})
	other, err := Add(ctx, f.env, "t2", "u2", TaskInput{Cron: "0 9 * * *", Prompt: "theirs"})
	require.NoError(t, err)

	list, err := List(ctx, f.db, "t1")
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, []string{first.ID, second.ID}, []string{list[0].ID, list[1].ID}, "oldest first")

	got, err := Get(ctx, f.db, "t1", first.ID)
	require.NoError(t, err)
	assert.Equal(t, "one", got.Prompt)
	_, err = Get(ctx, f.db, "t1", other.ID)
	apiErr(t, err, http.StatusNotFound, "TaskNotFound")

	empty, err := List(ctx, f.db, "nobody")
	require.NoError(t, err)
	assert.NotNil(t, empty)
	assert.Empty(t, empty)
}

func TestUpdate(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.add(t, TaskInput{Name: "n", Description: "d", Cron: "0 9 * * *", Prompt: "p", TargetAgentID: "a1"})
	time.Sleep(10 * time.Millisecond)

	// Partial: only the prompt changes; the schedule state is kept.
	got, err := Update(ctx, f.env, "t1", task.ID, TaskPatch{Prompt: new("p2")})
	require.NoError(t, err)
	assert.Equal(t, "p2", got.Prompt)
	assert.Equal(t, "n", *got.Name)
	assert.Equal(t, "a1", *got.TargetAgentID)
	assert.True(t, got.NextRunTime.Equal(*task.NextRunTime))
	assert.True(t, got.UpdatedAt.After(task.UpdatedAt), "config changes bump updated_at")

	// Clearing: "" un-pins the target and clears name/description.
	got, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{TargetAgentID: new(""), Name: new(""), Description: new("")})
	require.NoError(t, err)
	assert.Nil(t, got.TargetAgentID)
	assert.Nil(t, got.Name)
	assert.Nil(t, got.Description)

	// Disabling clears the runtime state; enabling restores it.
	got, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{Enabled: new(false)})
	require.NoError(t, err)
	assert.False(t, got.Enabled)
	assert.Nil(t, got.Status)
	assert.Nil(t, got.NextRunTime)
	got, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{Enabled: new(true)})
	require.NoError(t, err)
	assert.Equal(t, models.TaskStatusWaiting, *got.Status)
	require.NotNil(t, got.NextRunTime)
	assert.Equal(t, 9, got.NextRunTime.UTC().Hour())

	// A new schedule recomputes the next run.
	got, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{Cron: new("30 14 * * *")})
	require.NoError(t, err)
	assert.Equal(t, "30 14 * * *", got.Cron)
	assert.Equal(t, 14, got.NextRunTime.UTC().Hour())
	assert.Equal(t, 30, got.NextRunTime.UTC().Minute())

	_, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{Cron: new("*/2 * * * *")})
	apiErr(t, err, http.StatusBadRequest, "InvalidAutonomousInterval")

	// An unchanged schedule is not re-validated (tasks from older rules).
	require.NoError(t, f.db.Exec("UPDATE autonomous_tasks SET cron = '*/3 9 * * *' WHERE id = ?", task.ID).Error)
	got, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{Cron: new("*/3 9 * * *"), Prompt: new("p3")})
	require.NoError(t, err)
	assert.Equal(t, "p3", got.Prompt)
	_, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{TargetAgentID: new("foreign")})
	apiErr(t, err, http.StatusBadRequest, "InvalidTargetAgent")
	_, err = Update(ctx, f.env, "t1", task.ID, TaskPatch{Prompt: new("")})
	apiErr(t, err, http.StatusUnprocessableEntity, "ValidationError")
	_, err = Update(ctx, f.env, "t2", task.ID, TaskPatch{Prompt: new("x")})
	apiErr(t, err, http.StatusNotFound, "TaskNotFound")
}

func TestTaskPatchJSON(t *testing.T) {
	var p TaskPatch
	require.NoError(t, json.Unmarshal([]byte(`{"target_agent_id": null, "name": "x", "cron": null}`), &p))
	require.NotNil(t, p.TargetAgentID)
	assert.Equal(t, "", *p.TargetAgentID, "explicit null clears")
	assert.Equal(t, "x", *p.Name)
	assert.Nil(t, p.Description, "absent is unchanged")
	assert.Nil(t, p.Cron, "null on a required field is unchanged")
	assert.Nil(t, p.Enabled)
}

func TestDeleteRemovesExecutions(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "p"})
	require.NoError(t, f.db.Create(newExecution(task, models.ExecutionTriggerManual, new("u1"))).Error)

	apiErr(t, Delete(ctx, f.env, "t2", task.ID), http.StatusNotFound, "TaskNotFound")
	require.NoError(t, Delete(ctx, f.env, "t1", task.ID))
	var n int64
	require.NoError(t, f.db.Model(&models.AutonomousExecution{}).Where("task_id = ?", task.ID).Count(&n).Error)
	assert.Zero(t, n)
	apiErr(t, Delete(ctx, f.env, "t1", task.ID), http.StatusNotFound, "TaskNotFound")
}

func TestLookup(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.add(t, TaskInput{Name: "Digest", Description: "daily digest", Cron: "0 9 * * *", Prompt: "p"})
	lookup := Lookup(f.db)

	name, desc, cronExpr, ok := lookup(ctx, "t1", task.ID)
	require.True(t, ok)
	assert.Equal(t, []string{"Digest", "daily digest", "0 9 * * *"}, []string{name, desc, cronExpr})
	_, _, _, ok = lookup(ctx, "t2", task.ID)
	assert.False(t, ok, "another team's task")
	_, _, _, ok = lookup(ctx, "t1", "missing")
	assert.False(t, ok)

	// Edits are visible at once.
	_, err := Update(ctx, f.env, "t1", task.ID, TaskPatch{Name: new("Renamed")})
	require.NoError(t, err)
	name, _, _, _ = lookup(ctx, "t1", task.ID)
	assert.Equal(t, "Renamed", name)
}
