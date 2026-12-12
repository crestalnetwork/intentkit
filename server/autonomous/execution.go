package autonomous

import (
	"context"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
)

// StaleAfter is the age after which a running execution counts as orphaned
// by a crashed process: the next claim marks it interrupted. A younger one
// blocks new runs of its task. It matches the engine's default run timeout.
const StaleAfter = 30 * time.Minute

// resultMaxLength caps the final reply stored on an execution (runes).
const resultMaxLength = 500

// newExecution prepares the running execution of a task run.
func newExecution(t *models.AutonomousTask, trigger string, triggeredBy *string) *models.AutonomousExecution {
	agentID := models.LeadAgentID(t.TeamID)
	if t.TargetAgentID != nil {
		agentID = *t.TargetAgentID
	}
	return &models.AutonomousExecution{
		ID:            models.NewID(),
		TaskID:        t.ID,
		TeamID:        t.TeamID,
		AgentID:       agentID,
		TargetAgentID: t.TargetAgentID,
		ChatID:        t.ChatID(),
		MessageID:     models.NewID(),
		Trigger:       trigger,
		TriggeredBy:   triggeredBy,
		Status:        models.ExecutionRunning,
	}
}

// claimExecutions inserts running executions, at most one per task. A task
// whose running execution is older than StaleAfter has it marked
// interrupted first; one with a younger run is skipped (the partial unique
// index on running executions decides, race-free). It returns the ids
// inserted.
func claimExecutions(db *gorm.DB, execs []*models.AutonomousExecution) (map[string]bool, error) {
	if len(execs) == 0 {
		return nil, nil
	}
	taskIDs := make([]string, len(execs))
	for i, e := range execs {
		taskIDs[i] = e.TaskID
	}
	if err := db.Model(&models.AutonomousExecution{}).
		Where("task_id IN ? AND status = ? AND started_at <= ?", taskIDs, models.ExecutionRunning, time.Now().Add(-StaleAfter)).
		Updates(map[string]any{"status": models.ExecutionError, "error": "interrupted", "finished_at": gorm.Expr("now()")}).Error; err != nil {
		return nil, err
	}
	var b strings.Builder
	args := make([]any, 0, 9*len(execs))
	// started_at comes from the database clock.
	b.WriteString(`INSERT INTO autonomous_executions (id, task_id, team_id, agent_id, target_agent_id, chat_id,
		message_id, "trigger", triggered_by, status, input_tokens, output_tokens, cached_input_tokens,
		message_count, cold_start_cost) VALUES `)
	for i, e := range execs {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("(?, ?, ?, ?, ?, ?, ?, ?, ?, 'running', 0, 0, 0, 0, 0)")
		args = append(args, e.ID, e.TaskID, e.TeamID, e.AgentID, e.TargetAgentID, e.ChatID, e.MessageID, e.Trigger, e.TriggeredBy)
	}
	b.WriteString(" ON CONFLICT (task_id) WHERE status = 'running' DO NOTHING RETURNING id")
	var ids []string
	if err := db.Raw(b.String(), args...).Scan(&ids).Error; err != nil {
		return nil, err
	}
	started := make(map[string]bool, len(ids))
	for _, id := range ids {
		started[id] = true
	}
	return started, nil
}

// tally folds one output message of a run into its execution: tokens,
// credits (message-level LLM charges plus the per-tool-call charges, which
// are separate credit events), the message count, the cold start and the
// last agent reply (truncated).
func tally(e *models.AutonomousExecution, m *models.ChatMessage) {
	e.InputTokens += m.InputTokens
	e.OutputTokens += m.OutputTokens
	e.CachedInputTokens += m.CachedInputTokens
	e.MessageCount++
	if e.ColdStartCost == 0 {
		e.ColdStartCost = m.ColdStartCost
	}
	addCredit := func(c *decimal.Decimal) {
		if c == nil {
			return
		}
		if e.CreditCost == nil {
			e.CreditCost = new(decimal.Zero)
		}
		*e.CreditCost = e.CreditCost.Add(*c)
	}
	addCredit(m.CreditCost)
	for _, c := range m.ToolCalls.Data {
		addCredit(c.CreditCost)
	}
	if m.AuthorType == models.AuthorAgent && m.Message != "" {
		e.Result = new(truncateRunes(m.Message, resultMaxLength))
	}
}

// truncateRunes cuts s to at most n runes.
func truncateRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// finishExecution records a run's outcome and stats. A missing row (the
// task was deleted mid-run) is not an error.
func finishExecution(ctx context.Context, db *gorm.DB, e *models.AutonomousExecution, errText string) error {
	status := models.ExecutionSuccess
	if errText != "" {
		status = models.ExecutionError
	}
	if e.CreditCost != nil && e.CreditCost.IsZero() {
		e.CreditCost = nil
	}
	return db.WithContext(ctx).Model(&models.AutonomousExecution{}).Where("id = ?", e.ID).Updates(map[string]any{
		"status":              status,
		"error":               optional(errText),
		"result":              e.Result,
		"input_tokens":        e.InputTokens,
		"output_tokens":       e.OutputTokens,
		"cached_input_tokens": e.CachedInputTokens,
		"credit_cost":         e.CreditCost,
		"message_count":       e.MessageCount,
		"cold_start_cost":     e.ColdStartCost,
		"finished_at":         gorm.Expr("now()"),
	}).Error
}

// ExecutionPage is a page of executions, newest first.
type ExecutionPage struct {
	Data       []models.AutonomousExecution `json:"data"`
	HasMore    bool                         `json:"has_more"`
	NextCursor *string                      `json:"next_cursor"`
}

// ListExecutions returns a team task's executions, newest first, with ids
// below cursor when set (XIDs are time-ordered).
func ListExecutions(ctx context.Context, db *gorm.DB, teamID, taskID, cursor string, limit int) (*ExecutionPage, error) {
	q := db.WithContext(ctx).Where("task_id = ? AND team_id = ?", taskID, teamID)
	if cursor != "" {
		q = q.Where("id < ?", cursor)
	}
	rows := []models.AutonomousExecution{}
	if err := q.Order("id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		// Tell an unknown task from one without (more) runs.
		if _, err := Get(ctx, db, teamID, taskID); err != nil {
			return nil, err
		}
	}
	page := &ExecutionPage{Data: rows}
	if len(rows) > limit {
		page.Data, page.HasMore = rows[:limit], true
		page.NextCursor = new(page.Data[limit-1].ID)
	}
	return page, nil
}

// ExecutionMessages returns the log of one execution, oldest first: its
// trigger message (replying to itself) and every message replying to it.
func ExecutionMessages(ctx context.Context, db *gorm.DB, teamID, taskID, executionID string) ([]models.ChatMessage, error) {
	var e models.AutonomousExecution
	res := db.WithContext(ctx).Select("chat_id", "message_id").
		Where("id = ? AND task_id = ? AND team_id = ?", executionID, taskID, teamID).Limit(1).Find(&e)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		if _, err := Get(ctx, db, teamID, taskID); err != nil {
			return nil, err
		}
		return nil, errExecutionNotFound(executionID)
	}
	rows := []models.ChatMessage{}
	err := db.WithContext(ctx).Where("chat_id = ? AND reply_to = ?", e.ChatID, e.MessageID).Order("id").Find(&rows).Error
	return rows, err
}
