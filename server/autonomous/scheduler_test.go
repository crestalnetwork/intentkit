package autonomous

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
)

// slotBefore returns the latest fire time of expr at or before at, and the
// one after it.
func slotBefore(t *testing.T, expr string, at time.Time) (slot, next time.Time) {
	t.Helper()
	s, err := parseSchedule(expr)
	require.NoError(t, err)
	slot = latestFire(s, at)
	require.False(t, slot.IsZero())
	return slot, s.Next(slot)
}

func (f *fixture) scheduler() *Scheduler {
	s := NewScheduler(f.env, nil)
	s.init()
	return s
}

func (f *fixture) setNextRun(t *testing.T, id string, v any) {
	t.Helper()
	require.NoError(t, f.db.Exec("UPDATE autonomous_tasks SET next_run_time = ? WHERE id = ?", v, id).Error)
}

func (f *fixture) task(t *testing.T, id string) models.AutonomousTask {
	t.Helper()
	var task models.AutonomousTask
	require.NoError(t, f.db.Take(&task, "id = ?", id).Error)
	return task
}

func (f *fixture) executions(t *testing.T, taskID string) []models.AutonomousExecution {
	t.Helper()
	var rows []models.AutonomousExecution
	require.NoError(t, f.db.Where("task_id = ?", taskID).Order("id").Find(&rows).Error)
	return rows
}

func TestClaimDueSplitsWorkAcrossInstances(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const tasks, instances, perInstance = 30, 8, 5
	slot, next := slotBefore(t, "*/5 * * * *", time.Now())
	for range tasks {
		task := f.add(t, TaskInput{Cron: "*/5 * * * *", Prompt: "p", TargetAgentID: "a1"})
		f.setNextRun(t, task.ID, slot)
	}

	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range instances {
		s := f.scheduler()
		wg.Go(func() {
			<-start
			runs, err := s.claimDue(ctx, slot, perInstance)
			assert.NoError(t, err)
			assert.LessOrEqual(t, len(runs), perInstance, "an instance claims only what it can run")
			mu.Lock()
			for _, r := range runs {
				seen[r.task.ID]++
				assert.Equal(t, "u1", r.owner, "scheduled runs act as the team owner")
				assert.Equal(t, models.ExecutionTriggerCron, r.exec.Trigger)
			}
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	for id, n := range seen {
		assert.Equalf(t, 1, n, "task %s claimed once", id)
	}
	assert.Len(t, seen, tasks, "8 instances x 5 slots cover all 30 tasks")

	// Every claimed task advanced past the slot and has one running run.
	var rows []models.AutonomousTask
	require.NoError(t, f.db.Find(&rows).Error)
	for _, row := range rows {
		assert.True(t, row.NextRunTime.Equal(next))
		assert.Equal(t, models.TaskStatusRunning, *row.Status)
		execs := f.executions(t, row.ID)
		require.Len(t, execs, 1)
		e := execs[0]
		assert.Equal(t, models.ExecutionRunning, e.Status)
		assert.Equal(t, "a1", e.AgentID)
		assert.Equal(t, row.ChatID(), e.ChatID)
		assert.NotEmpty(t, e.MessageID)
		assert.Nil(t, e.TriggeredBy)
		assert.False(t, e.StartedAt.IsZero())
	}

	// Nothing is due any more for that slot.
	runs, err := f.scheduler().claimDue(ctx, slot, 100)
	require.NoError(t, err)
	assert.Empty(t, runs)
}

func TestClaimDueSkipsOverlapAndExpiresStale(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	s := f.scheduler()
	task := f.add(t, TaskInput{Cron: "*/5 * * * *", Prompt: "p"})
	before := f.task(t, task.ID)
	slot, next := slotBefore(t, task.Cron, time.Now())
	f.setNextRun(t, task.ID, nil) // NULL is due at once

	runs, err := s.claimDue(ctx, slot, 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	first := runs[0].exec
	assert.Equal(t, models.LeadAgentID("t1"), first.AgentID, "no target: the lead runs it")
	assert.Nil(t, first.TargetAgentID)
	assert.True(t, f.task(t, task.ID).UpdatedAt.Equal(before.UpdatedAt), "runtime writes keep updated_at")

	// The next slot overlaps the running execution: skipped, but consumed.
	sched, _ := parseSchedule(task.Cron)
	runs, err = s.claimDue(ctx, next, 10)
	require.NoError(t, err)
	assert.Empty(t, runs)
	assert.Len(t, f.executions(t, task.ID), 1)
	assert.True(t, f.task(t, task.ID).NextRunTime.Equal(sched.Next(next)))

	// A manual run is refused too.
	_, err = NewRunner(f.env, nil).RunNow(ctx, "t1", task.ID, "u1")
	assert.ErrorIs(t, err, ErrTaskRunning)

	// Once the running execution is stale it is marked interrupted.
	require.NoError(t, f.db.Exec("UPDATE autonomous_executions SET started_at = now() - interval '31 minutes' WHERE id = ?", first.ID).Error)
	runs, err = s.claimDue(ctx, sched.Next(next), 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	execs := f.executions(t, task.ID)
	require.Len(t, execs, 2)
	assert.Equal(t, first.ID, execs[0].ID)
	assert.Equal(t, models.ExecutionError, execs[0].Status)
	assert.Equal(t, "interrupted", *execs[0].Error)
	assert.NotNil(t, execs[0].FinishedAt)
	assert.Equal(t, runs[0].exec.ID, execs[1].ID)
	assert.Equal(t, models.ExecutionRunning, execs[1].Status)
}

func TestClaimDueEdgeCases(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	s := f.scheduler()
	monday := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)

	// Disabled tasks and tasks not yet due are not claimed.
	off := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "p", Enabled: new(false)})
	later := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "p"})
	f.setNextRun(t, later.ID, monday.Add(24*time.Hour))

	// A team without an owner (or a deleted team): advanced, never run.
	f.team("t3", "u3")
	require.NoError(t, f.db.Where("team_id = ?", "t3").Delete(&models.TeamMember{}).Error)
	orphan, err := Add(ctx, f.env, "t3", "u3", TaskInput{Cron: "0 9 * * *", Prompt: "p"})
	require.NoError(t, err)
	f.setNextRun(t, orphan.ID, monday)

	// The local system team needs no member row.
	local, err := Add(ctx, f.env, models.SystemID, models.SystemID, TaskInput{Cron: "0 9 * * *", Prompt: "p"})
	require.NoError(t, err)
	f.setNextRun(t, local.ID, monday)

	// A Python-era next_run_time on the wrong weekday (APScheduler counted
	// weekdays from Monday) self-heals.
	weekly := f.add(t, TaskInput{Cron: "0 9 * * 1", Prompt: "p"})
	f.setNextRun(t, weekly.ID, monday.Add(24*time.Hour))

	// A stored cron that cannot run is parked with an error status.
	broken := f.add(t, TaskInput{Cron: "0 9 * * *", Prompt: "p"})
	require.NoError(t, f.db.Exec("UPDATE autonomous_tasks SET cron = '50-10 9 * * *', next_run_time = NULL WHERE id = ?", broken.ID).Error)

	runs, err := s.claimDue(ctx, monday.Add(time.Minute), 10)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, local.ID, runs[0].task.ID)
	assert.Equal(t, models.SystemID, runs[0].owner)

	assert.Nil(t, f.task(t, off.ID).NextRunTime)
	assert.True(t, f.task(t, later.ID).NextRunTime.Equal(monday.Add(24*time.Hour)))
	assert.True(t, f.task(t, orphan.ID).NextRunTime.Equal(monday.Add(24*time.Hour)))
	assert.Empty(t, f.executions(t, orphan.ID))
	parked := f.task(t, broken.ID)
	assert.Equal(t, models.TaskStatusError, *parked.Status)
	assert.True(t, parked.NextRunTime.Equal(monday.Add(time.Minute+parkFor)))

	// The shifted weekly value comes due on Tuesday: no fire time within
	// the grace window, so it moves to the next Monday without a run.
	_, err = s.claimDue(ctx, monday.Add(24*time.Hour+time.Minute), 10)
	require.NoError(t, err)
	assert.Empty(t, f.executions(t, weekly.ID))
	assert.True(t, f.task(t, weekly.ID).NextRunTime.Equal(monday.AddDate(0, 0, 7)))

	// A full instance claims nothing.
	full := f.scheduler()
	for range cap(full.sem) {
		full.sem <- struct{}{}
	}
	f.setNextRun(t, later.ID, nil)
	full.tick(ctx, monday.Add(time.Minute))
	assert.Nil(t, f.task(t, later.ID).NextRunTime)
}

func TestLatestFireCoalescesWithinGrace(t *testing.T) {
	at := func(hm string) time.Time {
		v, err := time.Parse("15:04", hm)
		require.NoError(t, err)
		return time.Date(2026, 10, 11, v.Hour(), v.Minute(), 0, 0, time.UTC)
	}
	every5, err := parseSchedule("*/5 * * * *")
	require.NoError(t, err)
	assert.Equal(t, at("10:05"), latestFire(every5, at("10:05")))
	assert.Equal(t, at("10:05"), latestFire(every5, at("10:07").Add(30*time.Second)))
	hourly, err := parseSchedule("0 * * * *")
	require.NoError(t, err)
	assert.Equal(t, at("10:00"), latestFire(hourly, at("10:05")), "missed by the grace window at most")
	assert.True(t, latestFire(hourly, at("10:06")).IsZero(), "older slots are dropped")
}
