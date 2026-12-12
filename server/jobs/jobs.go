// Package jobs runs periodic maintenance (memory sweep, credit refills,
// thread cleanup) on a cron schedule in UTC.
//
// Every instance runs the same schedule; a slot is claimed by advancing
// scheduled_jobs.last_slot in one statement, so each slot runs exactly once
// across instances. Slots missed while no instance was up are skipped.
package jobs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/tracing"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// Job is a periodic task.
type Job struct {
	Name string
	// Spec is a standard 5-field cron expression, evaluated in UTC.
	Spec string
	Run  func(ctx context.Context) error
}

type entry struct {
	Job
	sched cron.Schedule
}

// Runner fires jobs on their schedules.
type Runner struct {
	db   *gorm.DB
	log  *zap.Logger
	jobs []entry
	wg   sync.WaitGroup
	now  func() time.Time
}

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// New validates the schedules.
func New(db *gorm.DB, log *zap.Logger, jobs ...Job) (*Runner, error) {
	r := &Runner{db: db, log: log.Named("jobs"), now: time.Now}
	for _, j := range jobs {
		s, err := parser.Parse(j.Spec)
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", j.Name, err)
		}
		r.jobs = append(r.jobs, entry{Job: j, sched: s})
	}
	return r, nil
}

// misfireGrace is how late a slot may still run: a slot that passed while
// every instance was restarting runs at startup instead of being lost.
const misfireGrace = 15 * time.Minute

// Run fires jobs until ctx ends, then waits for running jobs to return.
func (r *Runner) Run(ctx context.Context) {
	defer r.wg.Wait()
	now := r.now().UTC()
	for _, j := range r.jobs {
		if slot, ok := latestSlot(j.sched, now); ok {
			r.fire(ctx, j, slot)
		}
	}
	for {
		now := r.now().UTC()
		next := now.Add(24 * time.Hour)
		for _, j := range r.jobs {
			if t := j.sched.Next(now); t.Before(next) {
				next = t
			}
		}
		timer := time.NewTimer(next.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		for _, j := range r.jobs {
			// The slot this job is due for at next (if any).
			if !j.sched.Next(next.Add(-time.Second)).Equal(next) {
				continue
			}
			r.fire(ctx, j, next)
		}
	}
}

func (r *Runner) fire(ctx context.Context, j entry, slot time.Time) {
	claimed, err := r.claim(ctx, j.Name, slot)
	if err != nil {
		r.log.Error("claim job", zap.String("job", j.Name), zap.Error(err))
		return
	}
	if !claimed {
		return
	}
	r.wg.Go(func() {
		start := time.Now()
		ctx, end := tracing.Operation(ctx, "job "+j.Name)
		log := tracing.Context(r.log, ctx)
		var result error
		defer func() { end(result) }()
		defer func() {
			if p := recover(); p != nil {
				result = fmt.Errorf("job panicked")
				log.Error("job panicked", zap.String("job", j.Name), zap.Any("panic", p))
			}
		}()
		if err := j.Run(ctx); err != nil {
			result = err
			log.Error("job failed", zap.String("job", j.Name), zap.Duration("elapsed", time.Since(start)), zap.Error(err))
			return
		}
		log.Info("job done", zap.String("job", j.Name), zap.Duration("elapsed", time.Since(start)))
	})
}

// claim advances the job's last slot; it reports whether this instance won.
func (r *Runner) claim(ctx context.Context, name string, slot time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Exec(`
		INSERT INTO scheduled_jobs (name, last_slot, updated_at) VALUES (?, ?, now())
		ON CONFLICT (name) DO UPDATE SET last_slot = EXCLUDED.last_slot, updated_at = now()
		WHERE scheduled_jobs.last_slot < EXCLUDED.last_slot`, name, slot)
	return res.RowsAffected == 1, res.Error
}

// latestSlot returns the most recent slot of s within the misfire grace.
func latestSlot(s cron.Schedule, now time.Time) (time.Time, bool) {
	var last time.Time
	for t := s.Next(now.Add(-misfireGrace)); !t.After(now); t = s.Next(t) {
		last = t
	}
	return last, !last.IsZero()
}
