package models

import "time"

// TeamInvite maps the team_invites table: a code that adds its user to a
// team with a role, optionally limited in uses and lifetime.
type TeamInvite struct {
	ID        string     `gorm:"primaryKey" json:"id"`
	TeamID    string     `json:"team_id"`
	Code      string     `json:"code"`
	InvitedBy string     `json:"invited_by"`
	Role      string     `json:"role"`
	MaxUses   *int       `json:"max_uses"`
	UseCount  int        `json:"use_count"`
	ExpiresAt *time.Time `json:"expires_at"`
	CreatedAt time.Time  `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
}

// TableName implements gorm's Tabler.
func (TeamInvite) TableName() string { return "team_invites" }
