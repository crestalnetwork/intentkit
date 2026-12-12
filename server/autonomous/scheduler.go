package autonomous

import (
	"context"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Scheduler timing.
const (
	// misfireGrace is how late a run may still start: a slot missed by a
	// stall, a restart or saturated instances runs if it is at most this
	// old. Missed slots coalesce into the latest one.
	misfireGrace = 5 * time.Minute
	// parkFor delays the next look at a task whose stored cron cannot run.
	parkFor = 24 * time.Hour
	// tickJitter spreads the instances' wakeups a little.
	tickJitter = 2 * time.Second

	heartbeatKey = "intentkit:heartbeat:autonomous"
	heartbeatTTL = 16 * time.Minute
)

// Scheduler starts due task runs. Every instance runs one; it keeps no
// task state in memory. Once a minute it locks the due tasks it has room
// for (next_run_time passed, FOR UPDATE SKIP LOCKED, so instances split
// the work), advances their next_run_time past now and claims their
// executions (one running execution per task) in the same transaction:
// each slot runs exactly once across instances.
type Scheduler struct {
	// Runner executes the claimed runs (set Runner.Lead for lead tasks).
	Runner *Runner
	// MaxParallel bounds the scheduled runs this instance executes at
	// once. Zero means a quarter of MAX_CONCURRENT_RUNS (at least 1).
	MaxParallel int

	env *tool.Env
	log *zap.Logger
	sem chan struct{}
}

// NewScheduler returns a scheduler with its own runner.
func NewScheduler(env *tool.Env, eng *engine.Engine) *Scheduler {
	return &Scheduler{Runner: NewRunner(env, eng), env: env, log: env.Log.Named("autonomous")}
}

// Run schedules until ctx ends. Started runs continue; Runner.Wait waits
// for them.
func (s *Scheduler) Run(ctx context.Context) error {
	s.init()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
		s.tick(ctx, time.Now())
		now := time.Now()
		timer.Reset(now.Truncate(time.Minute).Add(time.Minute).Sub(now) + rand.N(tickJitter))
	}
}

func (s *Scheduler) init() {
	n := s.MaxParallel
	if n <= 0 {
		n = max(1, s.env.Config.MaxConcurrentRuns/4)
	}
	s.sem = make(chan struct{}, n)
}

// tick claims and starts the runs due at now, up to the free run slots.
// Only tick acquires slots, so the free count cannot shrink meanwhile.
func (s *Scheduler) tick(ctx context.Context, now time.Time) {
	s.heartbeat(ctx)
	free := cap(s.sem) - len(s.sem)
	if free == 0 {
		return
	}
	runs, err := s.claimDue(ctx, now, free)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("claim due autonomous tasks", zap.Error(err))
		}
		return
	}
	for _, r := range runs {
		s.sem <- struct{}{}
		s.Runner.start(&r.task, r.exec, r.owner, func() { <-s.sem })
	}
}

// claimedRun is a run this instance claimed.
type claimedRun struct {
	task  models.AutonomousTask
	exec  *models.AutonomousExecution
	owner string
	adv   int // index of the task's advance row
}

// dueTask is a locked due task with the user its runs act as.
type dueTask struct {
	models.AutonomousTask
	Owner *string
}

// claimDue claims up to limit due tasks in one transaction (a fixed number
// of statements however many are due). A task whose team has no owner, or
// whose last fire time is beyond the grace window, only has its next run
// advanced; one with a run still in progress skips this slot.
func (s *Scheduler) claimDue(ctx context.Context, now time.Time, limit int) ([]claimedRun, error) {
	var runs []claimedRun
	err := s.env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var due []dueTask
		if err := tx.Raw(`SELECT t.*, (SELECT m.user_id FROM team_members m
				WHERE m.team_id = t.team_id AND m.role = ? LIMIT 1) AS owner
			FROM autonomous_tasks t
			WHERE t.enabled AND (t.next_run_time IS NULL OR t.next_run_time <= ?)
			ORDER BY t.next_run_time NULLS FIRST
			LIMIT ? FOR UPDATE OF t SKIP LOCKED`, models.RoleOwner, now, limit).Scan(&due).Error; err != nil {
			return err
		}
		if len(due) == 0 {
			return nil
		}
		advance := make([]taskAdvance, 0, len(due))
		var execs []*models.AutonomousExecution
		for i := range due {
			t := &due[i]
			sched, err := parseSchedule(t.Cron)
			next := time.Time{}
			if err == nil {
				next = sched.Next(now)
			}
			if next.IsZero() {
				// A cron from before validation that cannot (or will never)
				// run: flag the task and look again in a day.
				s.log.Warn("task has an unusable cron", zap.String("task", t.ID), zap.String("cron", t.Cron))
				advance = append(advance, taskAdvance{t.ID, now.Add(parkFor), models.TaskStatusError})
				continue
			}
			owner := ownerOf(t)
			slot := latestFire(sched, now)
			if slot.IsZero() || owner == "" {
				if owner == "" {
					s.log.Warn("task skipped: team has no owner", zap.String("task", t.ID))
				}
				advance = append(advance, taskAdvance{t.ID, next, ""})
				continue
			}
			e := newExecution(&t.AutonomousTask, models.ExecutionTriggerCron, nil)
			execs = append(execs, e)
			runs = append(runs, claimedRun{task: t.AutonomousTask, exec: e, owner: owner, adv: len(advance)})
			advance = append(advance, taskAdvance{t.ID, next, ""})
		}
		started, err := claimExecutions(tx, execs)
		if err != nil {
			return err
		}
		kept := runs[:0]
		for _, r := range runs {
			if !started[r.exec.ID] {
				// The slot is consumed: overlapping runs are skipped.
				s.log.Warn("task skipped: a previous run is still in progress", zap.String("task", r.task.ID))
				continue
			}
			advance[r.adv].status = models.TaskStatusRunning
			kept = append(kept, r)
		}
		runs = kept
		return advanceTasks(tx, advance)
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

// ownerOf returns the user a scheduled run acts as: the team owner ("" for
// none, which includes deleted teams). The local "system" team may have no
// member row: Go does not seed it yet.
func ownerOf(t *dueTask) string {
	if t.Owner != nil {
		return *t.Owner
	}
	if t.TeamID == models.SystemID {
		return models.SystemID
	}
	return ""
}

// latestFire returns the latest fire time within the misfire grace up to
// now, or zero.
func latestFire(sched *cron.SpecSchedule, now time.Time) time.Time {
	var slot time.Time
	for t := sched.Next(now.Add(-misfireGrace - time.Second)); !t.IsZero() && !t.After(now); t = sched.Next(t) {
		slot = t
	}
	return slot
}

// taskAdvance is the new runtime state of a claimed task; an empty status
// keeps the current one.
type taskAdvance struct {
	id     string
	next   time.Time
	status string
}

// advanceTasks writes the runtime state of the claimed tasks in one
// statement. updated_at is left alone: it marks config changes only.
func advanceTasks(tx *gorm.DB, rows []taskAdvance) error {
	if len(rows) == 0 {
		return nil
	}
	var b strings.Builder
	args := make([]any, 0, 3*len(rows))
	b.WriteString(`UPDATE autonomous_tasks AS t SET next_run_time = v.next, status = COALESCE(v.status, t.status)
		FROM (VALUES `)
	for i, r := range rows {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("(?::varchar, ?::timestamptz, ?::varchar)")
		args = append(args, r.id, r.next, optional(r.status))
	}
	b.WriteString(") AS v(id, next, status) WHERE t.id = v.id")
	return tx.Exec(b.String(), args...).Error
}

func (s *Scheduler) heartbeat(ctx context.Context) {
	if s.env.Redis == nil {
		return
	}
	if err := s.env.Redis.Set(ctx, heartbeatKey, 1, heartbeatTTL).Err(); err != nil {
		s.log.Warn("autonomous heartbeat", zap.Error(err))
	}
}
