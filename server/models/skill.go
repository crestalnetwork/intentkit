package models

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// TeamSkill is an instruction pack a team writes for its agents.
type TeamSkill struct {
	ID          string    `gorm:"primaryKey" json:"id"`
	TeamID      string    `json:"team_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Content     string    `json:"content,omitempty"`
	LeadEnabled bool      `json:"lead_enabled"`
	CreatedBy   string    `json:"created_by"`
	UpdatedBy   string    `json:"updated_by"`
	CreatedAt   time.Time `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt   time.Time `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (TeamSkill) TableName() string { return "team_skills" }

// ListTeamSkillBriefs returns a team's skills without their content.
func ListTeamSkillBriefs(ctx context.Context, db *gorm.DB, teamID string) ([]TeamSkill, error) {
	rows := []TeamSkill{}
	err := db.WithContext(ctx).Omit("content").Where("team_id = ?", teamID).Order("name").Find(&rows).Error
	return rows, err
}

// GetTeamSkill loads one skill with its content; nil when missing.
func GetTeamSkill(ctx context.Context, db *gorm.DB, teamID, name string) (*TeamSkill, error) {
	var s TeamSkill
	err := db.WithContext(ctx).Take(&s, "team_id = ? AND name = ?", teamID, name).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}
