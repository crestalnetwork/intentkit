package models

import (
	"time"

	"github.com/shopspring/decimal"
)

// Autonomous task runtime statuses (scheduler-managed; NULL when disabled).
const (
	TaskStatusWaiting = "waiting"
	TaskStatusRunning = "running"
	TaskStatusError   = "error"
)

// Autonomous execution statuses.
const (
	ExecutionRunning = "running"
	ExecutionSuccess = "success"
	ExecutionError   = "error"
)

// How an autonomous execution was triggered.
const (
	ExecutionTriggerCron   = "cron"
	ExecutionTriggerManual = "manual"
)

// AutonomousTask maps the autonomous_tasks table: a team-owned prompt run
// on a cron schedule, directly on a target agent or through the team lead
// when TargetAgentID is NULL.
type AutonomousTask struct {
	ID            string  `gorm:"primaryKey" json:"id"`
	TeamID        string  `json:"team_id"`
	TargetAgentID *string `json:"target_agent_id"`
	CreatedBy     *string `json:"created_by"`
	Name          *string `json:"name"`
	Description   *string `json:"description"`
	Cron          string  `json:"cron"`
	Prompt        string  `json:"prompt"`
	Enabled       bool    `json:"enabled"`
	// Status and NextRunTime are runtime state written by the scheduler.
	// Writing them never bumps UpdatedAt, which marks config changes only.
	Status      *string    `json:"status"`
	NextRunTime *time.Time `json:"next_run_time"`
	CreatedAt   time.Time  `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt   time.Time  `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (AutonomousTask) TableName() string { return "autonomous_tasks" }

// ChatID is the thread every run of the task writes to.
func (t *AutonomousTask) ChatID() string { return AutonomousChatPrefix + t.ID }

// AutonomousExecution maps the autonomous_executions table: one run of a
// task. Its log is the run's chat messages: the trigger message (MessageID,
// replying to itself) and every output replying to it within ChatID.
type AutonomousExecution struct {
	ID     string `gorm:"primaryKey" json:"id"`
	TaskID string `json:"task_id"`
	TeamID string `json:"team_id"`
	// AgentID is the effective executor: the target agent, or the
	// synthetic team lead ("team-<team id>").
	AgentID           string           `json:"agent_id"`
	TargetAgentID     *string          `json:"target_agent_id"`
	ChatID            string           `json:"chat_id"`
	MessageID         string           `json:"message_id"`
	Trigger           string           `json:"trigger"`
	TriggeredBy       *string          `json:"triggered_by"`
	Status            string           `json:"status"`
	Error             *string          `json:"error"`
	Result            *string          `json:"result"`
	InputTokens       int64            `json:"input_tokens"`
	OutputTokens      int64            `json:"output_tokens"`
	CachedInputTokens int64            `json:"cached_input_tokens"`
	CreditCost        *decimal.Decimal `json:"credit_cost"`
	MessageCount      int              `json:"message_count"`
	ColdStartCost     float64          `json:"cold_start_cost"`
	StartedAt         time.Time        `gorm:"autoCreateTime:false;default:now()" json:"started_at"`
	FinishedAt        *time.Time       `json:"finished_at"`
}

// TableName implements gorm's Tabler.
func (AutonomousExecution) TableName() string { return "autonomous_executions" }
