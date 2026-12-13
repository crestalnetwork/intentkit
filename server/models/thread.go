package models

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"charm.land/fantasy"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ThreadMessage is one model-context message of a thread.
type ThreadMessage struct {
	ID        int64           `gorm:"primaryKey"`
	AgentID   string          `gorm:"column:agent_id"`
	ChatID    string          `gorm:"column:chat_id"`
	Message   json.RawMessage `gorm:"type:jsonb"`
	IsSummary bool
	CreatedAt time.Time `gorm:"autoCreateTime:false;default:now()"`
}

// TableName implements gorm's Tabler.
func (ThreadMessage) TableName() string { return "thread_messages" }

// StoredMessage is a decoded thread message.
type StoredMessage struct {
	IsSummary bool
	Message   fantasy.Message
}

// LoadThread returns the model context of a thread, oldest first. Messages
// that fail to decode (e.g. a provider type no longer registered) are
// skipped rather than failing the whole thread.
func LoadThread(ctx context.Context, db *gorm.DB, agentID, chatID string) ([]StoredMessage, error) {
	var rows []ThreadMessage
	err := db.WithContext(ctx).Select("message, is_summary").
		Where("agent_id = ? AND chat_id = ?", agentID, chatID).Order("id ASC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]StoredMessage, 0, len(rows))
	for _, r := range rows {
		var m fantasy.Message
		if err := json.Unmarshal(r.Message, &m); err != nil {
			continue
		}
		out = append(out, StoredMessage{IsSummary: r.IsSummary, Message: m})
	}
	return out, nil
}

// threadInsert builds a data-modifying CTE. The outer statement updates
// thread_states, so messages and the corresponding state commit together.
func threadInsert(agentID, chatID string, msgs []fantasy.Message) (string, []any, error) {
	if len(msgs) == 0 {
		return "", nil, nil
	}
	var q strings.Builder
	q.Grow(100 + len(msgs)*18)
	q.WriteString("WITH added AS (INSERT INTO thread_messages (agent_id, chat_id, message) VALUES ")
	args := make([]any, 0, 3*len(msgs)+5)
	for i, m := range msgs {
		b, err := json.Marshal(m)
		if err != nil {
			return "", nil, err
		}
		if i > 0 {
			q.WriteString(", ")
		}
		q.WriteString("(?, ?, ?::jsonb)")
		args = append(args, agentID, chatID, string(b))
	}
	q.WriteString(") ")
	return q.String(), args, nil
}

const touchThread = `INSERT INTO thread_states (agent_id, chat_id) VALUES (?, ?)
	ON CONFLICT (agent_id, chat_id) DO UPDATE SET updated_at = now()`

// AppendThread appends messages and marks the thread active for idle cleanup.
func AppendThread(ctx context.Context, db *gorm.DB, agentID, chatID string, msgs ...fantasy.Message) error {
	if len(msgs) == 0 {
		return nil
	}
	q, args, err := threadInsert(agentID, chatID, msgs)
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Exec(q+touchThread, append(args, agentID, chatID)...).Error
}

// AppendThreadInput appends the user's turn and returns the previous
// request's token estimate, time and todos in the same round trip.
func AppendThreadInput(ctx context.Context, db *gorm.DB, agentID, chatID string, msg fantasy.Message) (*ThreadState, error) {
	q, args, err := threadInsert(agentID, chatID, []fantasy.Message{msg})
	if err != nil {
		return nil, err
	}
	state := ThreadState{AgentID: agentID, ChatID: chatID}
	row := db.WithContext(ctx).Raw(q+touchThread+" RETURNING last_input_tokens, last_request_at, todos",
		append(args, agentID, chatID)...).Row()
	if err := row.Scan(&state.LastInputTokens, &state.LastRequestAt, &state.Todos); err != nil {
		return nil, err
	}
	return &state, nil
}

// ReplaceThread atomically replaces a thread's messages (a compaction).
// The caller holds the thread lock, so no rows are appended meanwhile.
func ReplaceThread(ctx context.Context, db *gorm.DB, agentID, chatID string, replacement []StoredMessage) error {
	rows := make([]ThreadMessage, 0, len(replacement))
	for _, m := range replacement {
		b, err := json.Marshal(m.Message)
		if err != nil {
			return err
		}
		rows = append(rows, ThreadMessage{AgentID: agentID, ChatID: chatID, Message: b, IsSummary: m.IsSummary})
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("agent_id = ? AND chat_id = ?", agentID, chatID).Delete(&ThreadMessage{}).Error; err != nil {
			return err
		}
		// A cancelled next request must not leave a pre-compaction token
		// count attached to the shorter context. Keep the time and todos.
		if err := tx.Model(&ThreadState{}).Where("agent_id = ? AND chat_id = ?", agentID, chatID).
			UpdateColumn("last_input_tokens", 0).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.Create(&rows).Error
	})
}

// ClearThread deletes the model context and runtime state of a thread.
func ClearThread(ctx context.Context, db *gorm.DB, agentID, chatID string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("agent_id = ? AND chat_id = ?", agentID, chatID).Delete(&ThreadMessage{}).Error; err != nil {
			return err
		}
		return tx.Where("agent_id = ? AND chat_id = ?", agentID, chatID).Delete(&ThreadState{}).Error
	})
}

// TodoItem is one entry of the write_todos list.
type TodoItem struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// ThreadState is the per-thread runtime state.
type ThreadState struct {
	AgentID         string `gorm:"primaryKey"`
	ChatID          string `gorm:"primaryKey"`
	LastInputTokens int64
	LastRequestAt   *time.Time
	Todos           JSONB[[]TodoItem]
	CreatedAt       time.Time `gorm:"autoCreateTime:false;default:now()"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime:false;default:now()"`
}

// TableName implements gorm's Tabler.
func (ThreadState) TableName() string { return "thread_states" }

// GetThreadState loads the thread state; a missing row yields a zero state.
func GetThreadState(ctx context.Context, db *gorm.DB, agentID, chatID string) (*ThreadState, error) {
	s := ThreadState{AgentID: agentID, ChatID: chatID}
	err := db.WithContext(ctx).Where("agent_id = ? AND chat_id = ?", agentID, chatID).Limit(1).Find(&s).Error
	return &s, err
}

// RecordRequest appends a complete model step with its size and timestamp.
// A failed message write cannot advance the estimate. A step without any
// messages still records the request. Concurrent todo edits are preserved.
func RecordRequest(ctx context.Context, db *gorm.DB, agentID, chatID string, inputTokens int64, at time.Time, msgs ...fantasy.Message) error {
	q, args, err := threadInsert(agentID, chatID, msgs)
	if err != nil {
		return err
	}
	args = append(args, agentID, chatID, inputTokens, at, at)
	return db.WithContext(ctx).Exec(q+`INSERT INTO thread_states
		(agent_id, chat_id, last_input_tokens, last_request_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (agent_id, chat_id) DO UPDATE SET
			last_input_tokens = EXCLUDED.last_input_tokens, last_request_at = EXCLUDED.last_request_at,
			updated_at = EXCLUDED.updated_at`, args...).Error
}

// SaveTodos stores the todo list of a thread.
func SaveTodos(ctx context.Context, db *gorm.DB, agentID, chatID string, todos []TodoItem) error {
	now := time.Now().UTC()
	s := ThreadState{AgentID: agentID, ChatID: chatID, Todos: NewJSONB(todos), UpdatedAt: now}
	if len(todos) == 0 {
		s.Todos = JSONB[[]TodoItem]{}
	}
	return db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "agent_id"}, {Name: "chat_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"todos", "updated_at"}),
	}).Create(&s).Error
}

// CleanupIdleThreads deletes the model context of threads idle since
// before, in batches. The chat log (chat_messages) is kept. It returns the
// number of threads removed.
func CleanupIdleThreads(ctx context.Context, db *gorm.DB, before time.Time, batch int) (int, error) {
	batch = max(batch, 1)
	total := 0
	for {
		// One statement per batch: the claimed keys drive both deletes.
		res := db.WithContext(ctx).Exec(`
			WITH idle AS (
				SELECT agent_id, chat_id FROM thread_states WHERE updated_at < ?
				ORDER BY updated_at LIMIT ? FOR UPDATE SKIP LOCKED
			), msgs AS (
				DELETE FROM thread_messages m USING idle
				WHERE m.agent_id = idle.agent_id AND m.chat_id = idle.chat_id
			)
			DELETE FROM thread_states s USING idle
			WHERE s.agent_id = idle.agent_id AND s.chat_id = idle.chat_id`, before, batch)
		n := int(res.RowsAffected)
		total += n
		if res.Error != nil || n < batch {
			return total, res.Error
		}
	}
}
