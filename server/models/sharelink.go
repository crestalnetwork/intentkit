package models

import "time"

// Share link target types.
const (
	ShareTargetChat = "chat"
	ShareTargetPost = "post"
)

// ShareLink maps the share_links table: time-limited public read access to
// a chat or a post. UserID and TeamID are empty for agent-initiated links.
type ShareLink struct {
	ID         string    `gorm:"primaryKey" json:"id"`
	TargetType string    `json:"target_type"`
	TargetID   string    `json:"target_id"`
	AgentID    string    `json:"agent_id"`
	UserID     *string   `json:"user_id"`
	TeamID     *string   `json:"team_id"`
	ViewCount  int       `json:"view_count"`
	CreatedAt  time.Time `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// TableName implements gorm's Tabler.
func (ShareLink) TableName() string { return "share_links" }
