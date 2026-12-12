package models

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PublicTeamID is the virtual team whose feed shows public agents' content.
const PublicTeamID = "public"

// Post limits.
const (
	PostSlugMaxLength = 60
	PostMaxTags       = 3
)

// AgentPost is a long-form post published by an agent.
type AgentPost struct {
	ID        string      `gorm:"primaryKey" json:"id"`
	AgentID   string      `json:"agent_id"`
	Title     string      `json:"title"`
	Cover     *string     `json:"cover"`
	Markdown  string      `json:"markdown"`
	Slug      *string     `json:"slug"`
	Excerpt   *string     `json:"excerpt"`
	Tags      StringArray `json:"tags"`
	CreatedAt time.Time   `gorm:"autoCreateTime:false" json:"created_at"`
}

// TableName implements gorm's Tabler.
func (AgentPost) TableName() string { return "agent_posts" }

// AgentActivity is a short timeline entry of an agent.
type AgentActivity struct {
	ID        string                    `gorm:"primaryKey" json:"id"`
	AgentID   string                    `json:"agent_id"`
	Text      string                    `json:"text"`
	Images    StringArray               `json:"images"`
	Video     *string                   `json:"video"`
	Link      *string                   `json:"link"`
	LinkMeta  JSONB[map[string]*string] `json:"link_meta"`
	PostID    *string                   `json:"post_id"`
	CreatedAt time.Time                 `gorm:"autoCreateTime:false" json:"created_at"`
}

// TableName implements gorm's Tabler.
func (AgentActivity) TableName() string { return "agent_activities" }

// TeamSubscription records a team following an agent's content.
type TeamSubscription struct {
	TeamID       string    `gorm:"primaryKey" json:"team_id"`
	AgentID      string    `gorm:"primaryKey" json:"agent_id"`
	SubscribedAt time.Time `gorm:"autoCreateTime:false;default:now()" json:"subscribed_at"`
}

// TableName implements gorm's Tabler.
func (TeamSubscription) TableName() string { return "team_subscriptions" }

type teamActivityFeed struct {
	TeamID     string `gorm:"primaryKey"`
	ActivityID string `gorm:"primaryKey"`
	AgentID    string
	CreatedAt  time.Time `gorm:"autoCreateTime:false"`
}

func (teamActivityFeed) TableName() string { return "team_activity_feed" }

type teamPostFeed struct {
	TeamID    string `gorm:"primaryKey"`
	PostID    string `gorm:"primaryKey"`
	AgentID   string
	CreatedAt time.Time `gorm:"autoCreateTime:false"`
}

func (teamPostFeed) TableName() string { return "team_post_feed" }

// feedTargets returns the teams receiving an agent's content: its
// subscribers, plus the public feed for public agents.
func feedTargets(ctx context.Context, tx *gorm.DB, agentID string) ([]string, error) {
	var teams []string
	if err := tx.WithContext(ctx).Model(&TeamSubscription{}).Where("agent_id = ?", agentID).Pluck("team_id", &teams).Error; err != nil {
		return nil, err
	}
	for _, t := range teams {
		if t == PublicTeamID {
			return teams, nil
		}
	}
	var vis *int
	if err := tx.WithContext(ctx).Model(&Agent{}).Select("visibility").Where("id = ?", agentID).Scan(&vis).Error; err != nil {
		return nil, err
	}
	if vis != nil && *vis >= VisibilityPublic {
		teams = append(teams, PublicTeamID)
	}
	return teams, nil
}

// CreateActivity inserts an activity and fans it out to subscribed teams'
// feeds. It returns the target teams (for channel pushes).
func CreateActivity(ctx context.Context, db *gorm.DB, a *AgentActivity) ([]string, error) {
	if a.ID == "" {
		a.ID = NewID()
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	var teams []string
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(a).Error; err != nil {
			return err
		}
		var err error
		teams, err = feedTargets(ctx, tx, a.AgentID)
		if err != nil || len(teams) == 0 {
			return err
		}
		rows := make([]teamActivityFeed, len(teams))
		for i, t := range teams {
			rows[i] = teamActivityFeed{TeamID: t, ActivityID: a.ID, AgentID: a.AgentID, CreatedAt: a.CreatedAt}
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
	})
	return teams, err
}

// CreatePost inserts a post and fans it out to subscribed teams' feeds.
func CreatePost(ctx context.Context, db *gorm.DB, p *AgentPost) error {
	if p.ID == "" {
		p.ID = NewID()
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(p).Error; err != nil {
			return err
		}
		teams, err := feedTargets(ctx, tx, p.AgentID)
		if err != nil || len(teams) == 0 {
			return err
		}
		rows := make([]teamPostFeed, len(teams))
		for i, t := range teams {
			rows[i] = teamPostFeed{TeamID: t, PostID: p.ID, AgentID: p.AgentID, CreatedAt: p.CreatedAt}
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error
	})
}

// RecentPosts returns an agent's latest posts without their body.
func RecentPosts(ctx context.Context, db *gorm.DB, agentID string, limit int) ([]AgentPost, error) {
	rows := []AgentPost{}
	err := db.WithContext(ctx).Omit("markdown").Where("agent_id = ?", agentID).
		Order("created_at DESC").Limit(limit).Find(&rows).Error
	return rows, err
}

// RecentActivities returns an agent's latest activities.
func RecentActivities(ctx context.Context, db *gorm.DB, agentID string, limit int) ([]AgentActivity, error) {
	rows := []AgentActivity{}
	err := db.WithContext(ctx).Where("agent_id = ?", agentID).Order("created_at DESC").Limit(limit).Find(&rows).Error
	return rows, err
}
