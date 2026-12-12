package content

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hack-fan/x/xerr"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
)

// Subscribe makes a team follow an agent's content: its own agents or
// public ones. Subscribing twice is a no-op.
func Subscribe(ctx context.Context, db *gorm.DB, teamID, agentID string) (*models.TeamSubscription, error) {
	a, err := findAgent(ctx, db, agentID, false)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, xerr.New(http.StatusNotFound, "AgentNotFound", fmt.Sprintf("Agent '%s' not found", agentID))
	}
	if !Accessible(a, teamID) {
		return nil, xerr.New(http.StatusForbidden, "Forbidden", "Agent is not public and does not belong to this team")
	}
	sub := models.TeamSubscription{TeamID: teamID, AgentID: agentID}
	tx := db.WithContext(ctx)
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).
		Select("team_id", "agent_id").Create(&sub).Error; err != nil {
		return nil, err
	}
	if err := tx.Take(&sub, "team_id = ? AND agent_id = ?", teamID, agentID).Error; err != nil {
		return nil, err
	}
	return &sub, nil
}

// Unsubscribe stops following an agent and drops its items from the
// team's feeds.
func Unsubscribe(ctx context.Context, db *gorm.DB, teamID, agentID string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, table := range []string{"team_subscriptions", "team_activity_feed", "team_post_feed"} {
			if err := tx.Exec("DELETE FROM "+table+" WHERE team_id = ? AND agent_id = ?", teamID, agentID).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// Subscriptions lists a team's subscriptions, newest first.
func Subscriptions(ctx context.Context, db *gorm.DB, teamID string) ([]models.TeamSubscription, error) {
	rows := []models.TeamSubscription{}
	err := db.WithContext(ctx).Where("team_id = ?", teamID).Order("subscribed_at DESC").Find(&rows).Error
	return rows, err
}
