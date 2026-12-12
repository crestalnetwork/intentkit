package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MaxAgentToolDataBytes caps all tool data stored for one agent.
const MaxAgentToolDataBytes = 10 << 20

// AgentToolData is per-agent persistent tool storage (agent_tool_data).
type AgentToolData struct {
	AgentID   string          `gorm:"primaryKey"`
	Tool      string          `gorm:"primaryKey"`
	Key       string          `gorm:"primaryKey"`
	Data      json.RawMessage `gorm:"type:jsonb"`
	Size      int
	CreatedAt time.Time `gorm:"autoCreateTime:false;default:now()"`
	UpdatedAt time.Time `gorm:"autoUpdateTime:false;default:now()"`
}

// TableName implements gorm's Tabler.
func (AgentToolData) TableName() string { return "agent_tool_data" }

// GetAgentToolData decodes a stored value into out; found is false when
// the key does not exist.
func GetAgentToolData(ctx context.Context, db *gorm.DB, agentID, toolName, key string, out any) (found bool, err error) {
	var row AgentToolData
	err = db.WithContext(ctx).Take(&row, "agent_id = ? AND tool = ? AND key = ?", agentID, toolName, key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(row.Data) == 0 || out == nil {
		return true, nil
	}
	return true, json.Unmarshal(row.Data, out)
}

// SaveAgentToolData upserts a value, enforcing the per-agent size cap.
func SaveAgentToolData(ctx context.Context, db *gorm.DB, agentID, toolName, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var used int64
	err = db.WithContext(ctx).Model(&AgentToolData{}).
		Where("agent_id = ? AND NOT (tool = ? AND key = ?)", agentID, toolName, key).
		Select("COALESCE(SUM(size), 0)").Scan(&used).Error
	if err != nil {
		return err
	}
	if used+int64(len(b)) > MaxAgentToolDataBytes {
		return fmt.Errorf("agent tool storage is full (%d MB limit)", MaxAgentToolDataBytes>>20)
	}
	now := time.Now().UTC()
	row := AgentToolData{AgentID: agentID, Tool: toolName, Key: key, Data: b, Size: len(b), CreatedAt: now, UpdatedAt: now}
	return db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "agent_id"}, {Name: "tool"}, {Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"data", "size", "updated_at"}),
	}).Create(&row).Error
}

// DeleteAgentToolData removes a value.
func DeleteAgentToolData(ctx context.Context, db *gorm.DB, agentID, toolName, key string) error {
	return db.WithContext(ctx).Where("agent_id = ? AND tool = ? AND key = ?", agentID, toolName, key).
		Delete(&AgentToolData{}).Error
}
