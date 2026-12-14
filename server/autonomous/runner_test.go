package autonomous

import (
	"context"
	"strings"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/models"
)

// runTick runs one scheduler tick and waits for its runs.
func runTick(s *Scheduler, at time.Time) {
	s.tick(context.Background(), at)
	s.Runner.Wait()
}

func systemPrompt(c fantasy.Call) string {
	return c.Prompt[0].Content[0].(fantasy.TextPart).Text
}

func TestScheduledRunEndToEnd(t *testing.T) {
	f := newFixture(t)
	fm := &fakellm.Model{Script: func(n int, _ fantasy.Call) []fantasy.StreamPart {
		return fakellm.TextParts("done #" + string(rune('1'+n)))
	}}
	eng := f.withEngine(t, fm)
	task := f.add(t, TaskInput{Name: "Digest", Description: "post a digest", Cron: "*/5 * * * *", Prompt: "write the digest", TargetAgentID: "a1"})
	slot, next := slotBefore(t, task.Cron, time.Now())
	f.setNextRun(t, task.ID, slot)

	s := NewScheduler(f.env, eng)
	s.init()
	runTick(s, slot)
	require.Len(t, fm.Calls(), 1)

	execs := f.executions(t, task.ID)
	require.Len(t, execs, 1)
	e := execs[0]
	assert.Equal(t, models.ExecutionSuccess, e.Status)
	assert.Nil(t, e.Error)
	assert.Equal(t, "done #1", *e.Result)
	assert.EqualValues(t, 100, e.InputTokens)
	assert.EqualValues(t, 10, e.OutputTokens)
	assert.Equal(t, 1, e.MessageCount)
	assert.NotNil(t, e.FinishedAt)
	row := f.task(t, task.ID)
	assert.Equal(t, models.TaskStatusWaiting, *row.Status)
	assert.True(t, row.NextRunTime.Equal(next))

	// The run's log: the trigger message (replying to itself) and the reply.
	log, err := ExecutionMessages(context.Background(), f.db, "t1", task.ID, e.ID)
	require.NoError(t, err)
	require.Len(t, log, 2)
	assert.Equal(t, e.MessageID, log[0].ID)
	assert.Equal(t, models.AuthorTrigger, log[0].AuthorType)
	assert.Equal(t, TriggerAuthorID, log[0].AuthorID)
	assert.Equal(t, "u1", *log[0].UserID)
	assert.Equal(t, "write the digest", log[0].Message)
	assert.Equal(t, models.AuthorAgent, log[1].AuthorType)
	assert.Equal(t, e.MessageID, *log[1].ReplyTo)
	_, err = ExecutionMessages(context.Background(), f.db, "t1", task.ID, "missing")
	apiErr(t, err, 404, "ExecutionNotFound")
	_, err = ExecutionMessages(context.Background(), f.db, "t2", task.ID, e.ID)
	apiErr(t, err, 404, "TaskNotFound")

	// The prompt names the task (engine TaskLookup).
	prompt := systemPrompt(fm.Calls()[0])
	assert.Contains(t, prompt, "You are running an autonomous task 'Digest' (ID: "+task.ID+"): post a digest")
	assert.Contains(t, prompt, "This task runs on schedule: */5 * * * *")
	assert.NotContains(t, prompt, "Current time is")
	input := fm.Calls()[0].Prompt[1].Content[0].(fantasy.TextPart).Text
	assert.Contains(t, input, "write the digest\n\n<current_time timezone=\"UTC\"")
	assert.Contains(t, input, log[0].CreatedAt.UTC().Format(time.RFC3339)+"</current_time>")

	// The same slot never runs twice: not on this instance, not on another.
	runTick(s, slot)
	other := NewScheduler(f.env, eng)
	other.init()
	runTick(other, slot)
	assert.Len(t, fm.Calls(), 1)

	// The next slot runs on a fresh thread: no history from the last run.
	runTick(s, next)
	require.Len(t, fm.Calls(), 2)
	msgs := fm.Calls()[1].Prompt
	require.Len(t, msgs, 2, "system prompt and the trigger only")
	assert.Equal(t, fantasy.MessageRoleUser, msgs[1].Role)
	assert.Len(t, f.executions(t, task.ID), 2)
}

func TestLeadAndFailedRuns(t *testing.T) {
	f := newFixture(t)
	fm := &fakellm.Model{Script: func(n int, _ fantasy.Call) []fantasy.StreamPart {
		if n == 1 {
			return failure()
		}
		return fakellm.TextParts("ok")
	}}
	eng := f.withEngine(t, fm)
	ctx := context.Background()
	runner := NewRunner(f.env, eng)

	// Without a lead provider a lead task fails without calling a model.
	lead := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "delegate", Enabled: new(false)})
	e, err := runner.RunNow(ctx, "t1", lead.ID, "u2")
	require.NoError(t, err)
	runner.Wait()
	got := f.executions(t, lead.ID)[0]
	assert.Equal(t, e.ID, got.ID)
	assert.Equal(t, models.ExecutionError, got.Status)
	assert.Equal(t, "Autonomous task exception: the team lead is not available", *got.Error)
	assert.Equal(t, models.ExecutionTriggerManual, got.Trigger)
	assert.Equal(t, "u2", *got.TriggeredBy)
	assert.Nil(t, f.task(t, lead.ID).Status, "manual runs leave the task status alone")
	var activity models.AgentActivity
	require.NoError(t, f.db.Where("agent_id = ?", models.LeadAgentID("t1")).Take(&activity).Error)
	assert.Equal(t, *got.Error, activity.Text)

	// With one, it runs on the synthetic lead agent.
	runner.Lead = fakeLead{}
	_, err = runner.RunNow(ctx, "t1", lead.ID, "u2")
	require.NoError(t, err)
	runner.Wait()
	got = f.executions(t, lead.ID)[1]
	assert.Equal(t, models.ExecutionSuccess, got.Status, "error: %v", got.Error)
	assert.Equal(t, models.LeadAgentID("t1"), got.AgentID)
	require.Len(t, fm.Calls(), 1)

	// A failed model call ends in a system message: an error execution.
	direct := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "p", TargetAgentID: "a1"})
	_, err = runner.RunNow(ctx, "t1", direct.ID, "u1")
	require.NoError(t, err)
	runner.Wait()
	got = f.executions(t, direct.ID)[0]
	assert.Equal(t, models.ExecutionError, got.Status)
	assert.Contains(t, *got.Error, "Task execution error: ")
	var n int64
	require.NoError(t, f.db.Model(&models.AgentActivity{}).Where("agent_id = ?", "a1").Count(&n).Error)
	assert.EqualValues(t, 1, n)

	_, err = runner.RunNow(ctx, "t2", direct.ID, "u1")
	apiErr(t, err, 404, "TaskNotFound")
}

func TestTally(t *testing.T) {
	one, two := decimal.RequireFromString("1.5"), decimal.RequireFromString("2")
	out := []models.ChatMessage{
		{AuthorType: models.AuthorTool, InputTokens: 10, OutputTokens: 1, CreditCost: &one,
			ToolCalls: models.NewJSONB([]models.ToolCall{{Name: "x", CreditCost: &two}}), ColdStartCost: 0.25},
		{AuthorType: models.AuthorAgent, Message: strings.Repeat("é", 600), InputTokens: 5, CachedInputTokens: 3},
		{AuthorType: models.AuthorSystem, Message: "boom"},
	}
	var e models.AutonomousExecution
	for i := range out {
		tally(&e, &out[i])
	}
	assert.EqualValues(t, 15, e.InputTokens)
	assert.EqualValues(t, 1, e.OutputTokens)
	assert.EqualValues(t, 3, e.CachedInputTokens)
	assert.Equal(t, "3.5", e.CreditCost.String())
	assert.Equal(t, 3, e.MessageCount)
	assert.InDelta(t, 0.25, e.ColdStartCost, 1e-9)
	assert.Equal(t, strings.Repeat("é", resultMaxLength), *e.Result)
	assert.Equal(t, "Task execution error: boom", classify(&out[2]))
	assert.Empty(t, classify(&out[1]))
	assert.Equal(t, "Unexpected result: empty response", classify(nil))
	assert.Equal(t, "Unexpected return error", classify(&out[0]))
	assert.Equal(t, "ab", truncateRunes("ab", 5))
}
