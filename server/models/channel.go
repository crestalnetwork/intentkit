package models

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/secret"
)

// Team channel types.
const (
	ChannelTelegram = "telegram"
	ChannelWechat   = "wechat"
	ChannelLark     = "lark"
	ChannelSlack    = "slack"
)

// TeamChannel maps team_channels: an IM channel of a team lead and its
// platform config (bot credentials, a bind token, or an OAuth install).
type TeamChannel struct {
	TeamID      string       `gorm:"primaryKey" json:"team_id"`
	ChannelType string       `gorm:"primaryKey" json:"channel_type"`
	Enabled     bool         `json:"enabled"`
	Config      SecretConfig `json:"config"`
	OwnerID     *string      `json:"owner_id"`
	CreatedBy   string       `json:"created_by"`
	CreatedAt   time.Time    `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt   time.Time    `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (TeamChannel) TableName() string { return "team_channels" }

// ConfigString returns a string field of the config, "" when absent or
// when it is a credential still sealed (its key is not configured), which
// must never be sent anywhere as the credential.
func (c *TeamChannel) ConfigString(key string) string {
	v, _ := c.Config.Data[key].(string)
	if secret.IsSealed(v) {
		return ""
	}
	return v
}

// SealedKeys lists the config's credentials still sealed: this instance
// lacks their encryption key, so ConfigString reads them as "".
func (c *TeamChannel) SealedKeys() []string {
	var keys []string
	for k, v := range c.Config.Data {
		if s, ok := v.(string); ok && secret.IsSealed(s) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// TeamChannelData maps team_channel_data: runtime state the channel bots
// keep per team (bot identity, status, Telegram whitelist, WeChat context
// token).
type TeamChannelData struct {
	TeamID      string                `gorm:"primaryKey" json:"team_id"`
	ChannelType string                `gorm:"primaryKey" json:"channel_type"`
	Data        JSONB[map[string]any] `json:"data"`
}

// TableName implements gorm's Tabler.
func (TeamChannelData) TableName() string { return "team_channel_data" }

// MergeChannelData merges patch into a team channel's runtime data in one
// statement (creating the row): defaults fill missing keys, existing ones
// are kept, patched ones replaced. Data that is not an object is replaced.
func MergeChannelData(ctx context.Context, db *gorm.DB, teamID, channelType string, defaults, patch map[string]any) error {
	// A nil map would encode as JSON null, which || treats as an array.
	if defaults == nil {
		defaults = map[string]any{}
	}
	if patch == nil {
		patch = map[string]any{}
	}
	d, err := json.Marshal(defaults)
	if err != nil {
		return err
	}
	p, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Exec(`INSERT INTO team_channel_data (team_id, channel_type, data)
		VALUES (?, ?, ?::jsonb || ?::jsonb)
		ON CONFLICT (team_id, channel_type) DO UPDATE SET data = EXCLUDED.data - ARRAY(SELECT jsonb_object_keys(?::jsonb))
			|| CASE WHEN jsonb_typeof(team_channel_data.data) = 'object' THEN team_channel_data.data ELSE '{}'::jsonb END
			|| ?::jsonb`,
		teamID, channelType, string(d), string(p), string(p), string(p)).Error
}

// TeamChannelChat maps team_channel_chats: an external chat bound to a team
// for a shared (centralized) bot, which routes inbound events by chat id.
type TeamChannelChat struct {
	ChannelType string    `gorm:"primaryKey" json:"channel_type"`
	ChatID      string    `gorm:"primaryKey" json:"chat_id"`
	TeamID      string    `json:"team_id"`
	ChatName    *string   `json:"chat_name"`
	CreatedAt   time.Time `gorm:"autoCreateTime:false;default:now()" json:"-"`
}

// TableName implements gorm's Tabler.
func (TeamChannelChat) TableName() string { return "team_channel_chats" }
