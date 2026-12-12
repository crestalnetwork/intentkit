package autonomous

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/tracing"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/systools"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// TriggerAuthorID is the author id of a run's trigger message.
const TriggerAuthorID = "autonomous"

// bookkeepingTimeout bounds the database writes after a run.
const bookkeepingTimeout = 30 * time.Second

// LeadProvider prepares runs on the team lead (implemented by the lead
// package; any api.LeadProvider satisfies it).
type LeadProvider interface {
	LeadRequest(ctx context.Context, teamID, userID string, req engine.Request) (engine.Request, error)
}

// Runner executes task runs, scheduled and manual. It is shared by the
// scheduler and the API of a process.
type Runner struct {
	// Lead runs tasks without a target agent; without it those runs fail
	// with an error on their execution.
	Lead LeadProvider

	env *tool.Env
	eng *engine.Engine
	log *zap.Logger
	wg  sync.WaitGroup
}

// NewRunner returns a runner on the engine.
func NewRunner(env *tool.Env, eng *engine.Engine) *Runner {
	return &Runner{env: env, eng: eng, log: env.Log.Named("autonomous")}
}

// Wait blocks until every started run has finished and been recorded.
func (r *Runner) Wait() { r.wg.Wait() }

// RunNow starts a manual run of a team's task on behalf of userID, also
// for disabled tasks. It returns the running execution once claimed, or
// ErrTaskRunning when a run is in progress; the run continues in the
// background.
func (r *Runner) RunNow(ctx context.Context, teamID, taskID, userID string) (*models.AutonomousExecution, error) {
	db := r.env.DB.WithContext(ctx)
	task, err := Get(ctx, db, teamID, taskID)
	if err != nil {
		return nil, err
	}
	exec := newExecution(task, models.ExecutionTriggerManual, &userID)
	started, err := claimExecutions(db, []*models.AutonomousExecution{exec})
	if err != nil {
		return nil, err
	}
	if !started[exec.ID] {
		return nil, ErrTaskRunning
	}
	r.start(task, exec, userID, nil)
	return exec, nil
}

// start runs a claimed execution in the background; done is called after
// the run is recorded.
func (r *Runner) start(t *models.AutonomousTask, exec *models.AutonomousExecution, userID string, done func()) {
	r.wg.Go(func() {
		if done != nil {
			defer done()
		}
		// Detached: a shutdown lets the run finish within the engine's
		// run timeout, like any other run.
		r.execute(context.Background(), t, exec, userID)
	})
}

// execute runs a claimed execution to completion and records it. Every
// run starts from an empty thread: history is never carried between runs
// (tasks keep what matters in their cron-scoped memory). Output is folded
// into the execution as it streams, so a run holds one message at a time.
func (r *Runner) execute(ctx context.Context, t *models.AutonomousTask, exec *models.AutonomousExecution, userID string) {
	ctx, end := tracing.Operation(ctx, "autonomous.execute")
	log := tracing.Context(r.log, ctx).With(zap.String("task", t.ID), zap.String("execution", exec.ID), zap.String("agent", exec.AgentID))
	var run *engine.Run
	var last *models.ChatMessage
	errText := ""
	defer func() {
		if p := recover(); p != nil {
			log.Error("autonomous run panicked", zap.Any("panic", p), zap.Stack("stack"))
			errText = fmt.Sprintf("Autonomous task exception: %v", p)
			if run != nil {
				run.Detach() // the engine must not block on unread frames
			}
		}
		if errText != "" {
			end(fmt.Errorf("task failed"))
		} else {
			end(nil)
		}
		r.record(exec, errText, log)
	}()

	if err := r.eng.ClearThread(ctx, exec.AgentID, exec.ChatID); err != nil {
		log.Warn("clear task thread", zap.Error(err))
	}
	trigger := models.AuthorTrigger
	req := engine.Request{
		Message: models.ChatMessage{
			ID:         exec.MessageID,
			AgentID:    exec.AgentID,
			ChatID:     exec.ChatID,
			UserID:     &userID,
			AuthorID:   TriggerAuthorID,
			AuthorType: trigger,
			ThreadType: &trigger,
			Message:    t.Prompt,
		},
		TeamID: t.TeamID,
	}
	if t.TargetAgentID == nil {
		if r.Lead == nil {
			errText = "Autonomous task exception: the team lead is not available"
			return
		}
		var err error
		if req, err = r.Lead.LeadRequest(ctx, t.TeamID, userID, req); err != nil {
			errText = fmt.Sprintf("Autonomous task exception: %v", err)
			return
		}
	}
	run = r.eng.Stream(ctx, req)
	for m := range run.Frames() {
		if m.Pending {
			continue
		}
		tally(exec, &m)
		last = &m
	}
	errText = classify(last)
}

// classify reads a run's outcome from its last message.
func classify(last *models.ChatMessage) string {
	switch {
	case last == nil:
		return "Unexpected result: empty response"
	case last.AuthorType == models.AuthorAgent:
		return ""
	case last.AuthorType == models.AuthorSystem:
		return "Task execution error: " + last.Message
	default:
		return "Unexpected return error"
	}
}

// record finalizes the execution, resets the task status after a cron
// run and surfaces an error as an agent activity. All best effort.
func (r *Runner) record(exec *models.AutonomousExecution, errText string, log *zap.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), bookkeepingTimeout)
	defer cancel()
	db := r.env.DB.WithContext(ctx)
	if err := finishExecution(ctx, db, exec, errText); err != nil {
		log.Warn("finish execution", zap.Error(err))
	}
	if exec.Trigger == models.ExecutionTriggerCron {
		// Runtime state only: updated_at is left alone.
		if err := db.Model(&models.AutonomousTask{}).Where("id = ? AND enabled", exec.TaskID).
			UpdateColumn("status", models.TaskStatusWaiting).Error; err != nil {
			log.Warn("reset task status", zap.Error(err))
		}
	}
	if errText == "" {
		log.Info("autonomous run finished", zap.Int("messages", exec.MessageCount))
		return
	}
	log.Warn("autonomous run failed", zap.String("error", errText))
	a := &models.AgentActivity{AgentID: exec.AgentID, Text: errText}
	if err := systools.PublishActivity(ctx, db, a); err != nil {
		log.Warn("create error activity", zap.Error(err))
	}
}
