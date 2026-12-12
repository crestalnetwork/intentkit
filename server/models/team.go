package models

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"
)

// Built-in user and team ids: SystemID is the one the local API acts as,
// PredefinedID owns the curated public agents.
const (
	SystemID     = "system"
	PredefinedID = "predefined"
)

// Team roles.
const (
	RoleOwner  = "owner"
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// RoleLevel orders roles: owner > admin > member; unknown is 0.
func RoleLevel(role string) int {
	switch role {
	case RoleOwner:
		return 3
	case RoleAdmin:
		return 2
	case RoleMember:
		return 1
	}
	return 0
}

// LeadAgentPrefix prefixes a team id to form its lead's synthetic agent id.
const LeadAgentPrefix = "team-"

// LeadAgentID returns the synthetic agent id of a team's lead.
func LeadAgentID(teamID string) string { return LeadAgentPrefix + teamID }

// LeadAgentConfig is the team lead's customizable identity.
type LeadAgentConfig struct {
	Name        string `json:"name,omitempty"`
	Avatar      string `json:"avatar,omitempty"`
	Personality string `json:"personality,omitempty"`
}

// Team maps the teams table.
type Team struct {
	ID                   string                 `gorm:"primaryKey" json:"id"`
	Name                 string                 `json:"name"`
	Avatar               *string                `json:"avatar"`
	CreatedBy            *string                `json:"-"`
	DefaultChannel       *string                `json:"default_channel"`
	DefaultChannelChatID *string                `json:"default_channel_chat_id"`
	Plan                 string                 `json:"plan"`
	PublicAgentLimit     int                    `json:"public_agent_limit"`
	PlanExpiresAt        *time.Time             `json:"plan_expires_at"`
	NextCreditIssueAt    *time.Time             `json:"next_credit_issue_at"`
	LeadAgent            JSONB[LeadAgentConfig] `json:"-"`
	CreatedAt            time.Time              `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt            time.Time              `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (Team) TableName() string { return "teams" }

// GetTeam loads a team by id.
func GetTeam(ctx context.Context, db *gorm.DB, id string) (*Team, error) {
	var t Team
	if err := db.WithContext(ctx).Take(&t, "id = ?", id).Error; err != nil {
		return nil, notFound(err)
	}
	return &t, nil
}

// TeamMember maps the team_members table.
type TeamMember struct {
	TeamID   string    `gorm:"primaryKey" json:"team_id"`
	UserID   string    `gorm:"primaryKey" json:"user_id"`
	Role     string    `json:"role"`
	JoinedAt time.Time `gorm:"autoCreateTime:false;default:now()" json:"joined_at"`
}

// TableName implements gorm's Tabler.
func (TeamMember) TableName() string { return "team_members" }

// MemberRole returns the user's role in the team, or "" when not a member.
func MemberRole(ctx context.Context, db *gorm.DB, teamID, userID string) (string, error) {
	var m TeamMember
	err := db.WithContext(ctx).Select("role").Take(&m, "team_id = ? AND user_id = ?", teamID, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	return m.Role, err
}

// TeamOwner returns the owner's user id.
func TeamOwner(ctx context.Context, db *gorm.DB, teamID string) (string, error) {
	var m TeamMember
	err := db.WithContext(ctx).Select("user_id").Take(&m, "team_id = ? AND role = ?", teamID, RoleOwner).Error
	if err != nil {
		return "", notFound(err)
	}
	return m.UserID, nil
}

// User maps the users table.
type User struct {
	ID                  string                `gorm:"primaryKey" json:"id"`
	NFTCount            int                   `gorm:"column:nft_count" json:"nft_count"`
	Name                *string               `json:"name"`
	Avatar              *string               `json:"avatar"`
	Email               *string               `json:"email"`
	XUsername           *string               `gorm:"column:x_username" json:"x_username"`
	GithubUsername      *string               `json:"github_username"`
	TelegramUsername    *string               `json:"telegram_username"`
	TelegramID          *string               `json:"telegram_id"`
	WechatID            *string               `json:"wechat_id"`
	LarkID              *string               `json:"lark_id"`
	SlackID             *string               `json:"slack_id"`
	Timezone            *string               `json:"timezone"`
	Language            *string               `json:"language"`
	Extra               JSONB[map[string]any] `json:"extra"`
	EVMWalletAddress    *string               `gorm:"column:evm_wallet_address" json:"evm_wallet_address"`
	SolanaWalletAddress *string               `json:"solana_wallet_address"`
	ServerWalletAddress *string               `json:"server_wallet_address"`
	LinkedAccounts      JSONB[map[string]any] `json:"linked_accounts"`
	CurrentTeamID       *string               `json:"current_team_id"`
	SyncedAt            *time.Time            `json:"synced_at"`
	CreatedAt           time.Time             `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt           time.Time             `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (User) TableName() string { return "users" }

// GetUser loads a user; a missing row yields nil without error.
func GetUser(ctx context.Context, db *gorm.DB, id string) (*User, error) {
	var u User
	err := db.WithContext(ctx).Limit(1).Find(&u, "id = ?", id).Error
	if err != nil || u.ID == "" {
		return nil, err
	}
	return &u, nil
}

// GetUserContact loads the user fields the system prompt shows; nil when
// missing.
func GetUserContact(ctx context.Context, db *gorm.DB, id string) (*User, error) {
	var u User
	err := db.WithContext(ctx).Select("id, email, x_username, telegram_username, timezone, evm_wallet_address").
		Limit(1).Find(&u, "id = ?", id).Error
	if err != nil || u.ID == "" {
		return nil, err
	}
	return &u, nil
}

// EnsureBuiltinTeam creates a built-in user, the team of the same id and
// the user's owner membership (SystemID, PredefinedID).
func EnsureBuiltinTeam(ctx context.Context, db *gorm.DB, id string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, q := range []string{
			`INSERT INTO users (id, nft_count) VALUES (@id, 0) ON CONFLICT (id) DO NOTHING`,
			`INSERT INTO teams (id, name) VALUES (@id, @id) ON CONFLICT (id) DO NOTHING`,
			`INSERT INTO team_members (team_id, user_id, role) VALUES (@id, @id, 'owner') ON CONFLICT DO NOTHING`,
		} {
			if err := tx.Exec(q, sql.Named("id", id)).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
