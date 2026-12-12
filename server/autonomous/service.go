// Package autonomous runs team-owned scheduled tasks: a prompt executed on
// a cron schedule, directly on a target agent or through the team lead.
//
// The service (CRUD) is shared by the HTTP API and the team lead's tools.
// The scheduler runs in every instance; a run slot is claimed in Postgres,
// so each scheduled run executes exactly once across instances. Each run
// is recorded as an execution whose log is its chat messages.
package autonomous

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/hack-fan/x/xerr"
	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// Field limits (characters).
const (
	MaxNameLength        = 50
	MaxDescriptionLength = 200
	MaxPromptLength      = 20000
)

// ErrTaskRunning is returned when a run of the task is already in progress.
var ErrTaskRunning = xerr.New(http.StatusConflict, "AutonomousTaskRunning", "Task is currently running, try again later.")

func errTaskNotFound(id string) error {
	return xerr.New(http.StatusNotFound, "TaskNotFound", fmt.Sprintf("Autonomous task with ID %s not found.", id))
}

func errExecutionNotFound(id string) error {
	return xerr.New(http.StatusNotFound, "ExecutionNotFound", fmt.Sprintf("Autonomous execution with ID %s not found.", id))
}

func errInvalidTarget(id string) error {
	return xerr.New(http.StatusBadRequest, "InvalidTargetAgent", fmt.Sprintf("Target agent %s is not an active agent of this team.", id))
}

func invalid(msg string) error {
	return xerr.New(http.StatusUnprocessableEntity, "ValidationError", msg)
}

// TaskInput creates a task. An empty TargetAgentID runs the task through
// the team lead, which decides delegation from the prompt; nil Enabled
// means enabled.
type TaskInput struct {
	TargetAgentID string `json:"target_agent_id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Cron          string `json:"cron"`
	Prompt        string `json:"prompt"`
	Enabled       *bool  `json:"enabled"`
}

// TaskPatch updates a task; nil fields are unchanged. For TargetAgentID,
// Name and Description an empty string (or JSON null) clears the value:
// a cleared target runs the task through the team lead.
type TaskPatch struct {
	TargetAgentID *string `json:"target_agent_id"`
	Name          *string `json:"name"`
	Description   *string `json:"description"`
	Cron          *string `json:"cron"`
	Prompt        *string `json:"prompt"`
	Enabled       *bool   `json:"enabled"`
}

// UnmarshalJSON maps an explicit null on a clearable field to "" (clear),
// keeping absent fields nil (unchanged).
func (p *TaskPatch) UnmarshalJSON(b []byte) error {
	type plain TaskPatch
	if err := json.Unmarshal(b, (*plain)(p)); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	for key, dst := range map[string]**string{
		"target_agent_id": &p.TargetAgentID, "name": &p.Name, "description": &p.Description,
	} {
		if v, ok := raw[key]; ok && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			*dst = new(string)
		}
	}
	return nil
}

// checkLengths applies the field limits to the fields given (nil skips).
func checkLengths(name, desc, prompt *string) error {
	for _, f := range []struct {
		field string
		v     *string
		limit int
	}{{"name", name, MaxNameLength}, {"description", desc, MaxDescriptionLength}, {"prompt", prompt, MaxPromptLength}} {
		if f.v != nil && utf8.RuneCountInString(*f.v) > f.limit {
			return invalid(fmt.Sprintf("Field '%s' must be at most %d characters", f.field, f.limit))
		}
	}
	return nil
}

func (in *TaskInput) validate() error {
	if in.Prompt == "" {
		return invalid("Field 'prompt' is required")
	}
	return checkLengths(&in.Name, &in.Description, &in.Prompt)
}

func (p *TaskPatch) validate() error {
	if p.Prompt != nil && *p.Prompt == "" {
		return invalid("Field 'prompt' must not be empty")
	}
	return checkLengths(p.Name, p.Description, p.Prompt)
}

// optional maps "" to nil.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// List returns the team's tasks, oldest first.
func List(ctx context.Context, db *gorm.DB, teamID string) ([]models.AutonomousTask, error) {
	rows := []models.AutonomousTask{}
	err := db.WithContext(ctx).Where("team_id = ?", teamID).Order("created_at, id").Find(&rows).Error
	return rows, err
}

// Get returns one task of the team (404 TaskNotFound otherwise).
func Get(ctx context.Context, db *gorm.DB, teamID, taskID string) (*models.AutonomousTask, error) {
	return findTask(db.WithContext(ctx), teamID, taskID)
}

// findTask loads a team's task with q's clauses (e.g. a row lock).
func findTask(q *gorm.DB, teamID, taskID string) (*models.AutonomousTask, error) {
	var t models.AutonomousTask
	err := q.Where("id = ? AND team_id = ?", taskID, teamID).Take(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errTaskNotFound(taskID)
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// validateTarget checks the agent exists, belongs to the team and is not
// archived.
func validateTarget(ctx context.Context, db *gorm.DB, teamID, agentID string) error {
	var n int64
	if err := db.WithContext(ctx).Model(&models.Agent{}).
		Where("id = ? AND team_id = ? AND archived_at IS NULL", agentID, teamID).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return errInvalidTarget(agentID)
	}
	return nil
}

// Add creates a task for the team, attributed to userID.
func Add(ctx context.Context, env *tool.Env, teamID, userID string, in TaskInput) (*models.AutonomousTask, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	sched, err := ParseCron(in.Cron)
	if err != nil {
		return nil, err
	}
	if in.TargetAgentID != "" {
		if err := validateTarget(ctx, env.DB, teamID, in.TargetAgentID); err != nil {
			return nil, err
		}
	}
	t := &models.AutonomousTask{
		ID:            models.NewID(),
		TeamID:        teamID,
		TargetAgentID: optional(in.TargetAgentID),
		CreatedBy:     optional(userID),
		Name:          optional(in.Name),
		Description:   optional(in.Description),
		Cron:          in.Cron,
		Prompt:        in.Prompt,
		Enabled:       in.Enabled == nil || *in.Enabled,
	}
	if t.Enabled {
		t.Status, t.NextRunTime = new(models.TaskStatusWaiting), new(sched.Next(time.Now()).UTC())
	}
	// created_at/updated_at come from the database clock (RETURNING), which
	// the scheduler's incremental refresh compares against.
	if err := env.DB.WithContext(ctx).Create(t).Error; err != nil {
		return nil, err
	}
	return t, nil
}

// Update changes the given fields of a team's task. Disabling clears the
// runtime state; enabling or changing the schedule recomputes the next run.
func Update(ctx context.Context, env *tool.Env, teamID, taskID string, in TaskPatch) (*models.AutonomousTask, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	set := map[string]any{"updated_at": gorm.Expr("now()")}
	if in.TargetAgentID != nil {
		if *in.TargetAgentID != "" {
			if err := validateTarget(ctx, env.DB, teamID, *in.TargetAgentID); err != nil {
				return nil, err
			}
		}
		set["target_agent_id"] = optional(*in.TargetAgentID)
	}
	if in.Name != nil {
		set["name"] = optional(*in.Name)
	}
	if in.Description != nil {
		set["description"] = optional(*in.Description)
	}
	if in.Prompt != nil {
		set["prompt"] = *in.Prompt
	}
	var out *models.AutonomousTask
	err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		t, err := findTask(tx.Clauses(clause.Locking{Strength: "UPDATE"}), teamID, taskID)
		if err != nil {
			return err
		}
		var sched *cron.SpecSchedule // set when the schedule changes
		if in.Cron != nil && *in.Cron != t.Cron {
			// Only a new schedule is validated: clients send the whole
			// form, and a task created under older rules stays editable.
			if sched, err = ParseCron(*in.Cron); err != nil {
				return err
			}
			set["cron"] = *in.Cron
		}
		enabled := t.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
			set["enabled"] = enabled
		}
		if !enabled {
			set["status"], set["next_run_time"] = nil, nil
		} else {
			if t.Status == nil {
				set["status"] = models.TaskStatusWaiting
			}
			if sched == nil && !t.Enabled {
				// Re-enabled: schedule from now (nil for a broken legacy cron).
				sched, _ = parseSchedule(t.Cron)
			}
			if sched != nil {
				set["next_run_time"] = sched.Next(time.Now()).UTC()
			}
		}
		out = t
		return tx.Model(out).Clauses(clause.Returning{}).Updates(set).Error
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Delete removes a team's task with its execution history. A run in
// flight finishes; its execution record is gone.
func Delete(ctx context.Context, env *tool.Env, teamID, taskID string) error {
	err := env.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id = ? AND team_id = ?", taskID, teamID).Delete(&models.AutonomousTask{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errTaskNotFound(taskID)
		}
		return tx.Where("task_id = ?", taskID).Delete(&models.AutonomousExecution{}).Error
	})
	return err
}

// Lookup returns the engine's task lookup: the name, description and cron
// of the task a run executes. teamID, when set, must own the task.
func Lookup(db *gorm.DB) engine.TaskLookup {
	return func(ctx context.Context, teamID, taskID string) (string, string, string, bool) {
		var t models.AutonomousTask
		q := db.WithContext(ctx).Select("name", "description", "cron").Where("id = ?", taskID)
		if teamID != "" {
			q = q.Where("team_id = ?", teamID)
		}
		if res := q.Limit(1).Find(&t); res.Error != nil || res.RowsAffected == 0 {
			return "", "", "", false
		}
		deref := func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		}
		return deref(t.Name), deref(t.Description), t.Cron, true
	}
}
