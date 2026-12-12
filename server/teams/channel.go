package teams

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
)

// DefaultChannel is a team's notification target.
type DefaultChannel struct {
	DefaultChannel       *string `json:"default_channel"`
	DefaultChannelChatID *string `json:"default_channel_chat_id"`
}

// GetDefaultChannel returns the team's default channel (all null for an
// unknown team).
func GetDefaultChannel(ctx context.Context, db *gorm.DB, teamID string) (DefaultChannel, error) {
	var out DefaultChannel
	err := db.WithContext(ctx).Model(&models.Team{}).Select("default_channel, default_channel_chat_id").
		Where("id = ?", teamID).Limit(1).Scan(&out).Error
	return out, err
}

// SetDefaultChannel makes a configured, enabled channel the default.
func SetDefaultChannel(ctx context.Context, db *gorm.DB, teamID, channelType string) error {
	var ch []models.TeamChannel
	if err := db.WithContext(ctx).Where("team_id = ? AND channel_type = ?", teamID, channelType).Limit(1).Find(&ch).Error; err != nil {
		return err
	}
	if len(ch) == 0 {
		return Error(fmt.Sprintf("Channel '%s' is not configured for this team", channelType))
	}
	if !ch[0].Enabled {
		return Error(fmt.Sprintf("Channel '%s' is not enabled for this team", channelType))
	}
	res := db.WithContext(ctx).Model(&models.Team{}).Where("id = ?", teamID).
		Updates(map[string]any{"default_channel": channelType, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return Error(fmt.Sprintf("Team '%s' not found", teamID))
	}
	return nil
}

// SetChannel creates or replaces a team channel's config and enables it.
// A newly added channel becomes the default when the team has none.
// Callers validate config for the channel type.
func SetChannel(ctx context.Context, db *gorm.DB, teamID, channelType string, config map[string]any, createdBy string) (*models.TeamChannel, error) {
	now := time.Now().UTC()
	ch := models.TeamChannel{
		TeamID: teamID, ChannelType: channelType, Enabled: true, Config: models.NewSecretConfig(config),
		CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now,
	}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing int64
		if err := tx.Model(&models.TeamChannel{}).Where("team_id = ? AND channel_type = ?", teamID, channelType).
			Count(&existing).Error; err != nil {
			return err
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "team_id"}, {Name: "channel_type"}},
			DoUpdates: clause.AssignmentColumns([]string{"config", "enabled", "updated_at"}),
		}).Create(&ch).Error; err != nil {
			return err
		}
		if existing > 0 {
			return nil
		}
		return tx.Exec(`UPDATE teams SET default_channel = ?, updated_at = now()
			WHERE id = ? AND default_channel IS NULL`, channelType, teamID).Error
	})
	if err != nil {
		return nil, err
	}
	var out models.TeamChannel
	err = db.WithContext(ctx).Take(&out, "team_id = ? AND channel_type = ?", teamID, channelType).Error
	return &out, err
}
