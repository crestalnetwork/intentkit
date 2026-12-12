package lead

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"time"

	"github.com/hack-fan/x/xerr"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/teams"
)

// channelSpec describes a channel type: the prefix of the lead's chat ids
// ("{prefix}:{team_id}:{raw chat id}") and the string fields a
// user-supplied config must carry (optional ones may be null). A channel's
// author type is its name, and its user binding column is "{name}_id".
type channelSpec struct {
	prefix             string
	required, optional []string
}

var channelSpecs = map[string]channelSpec{
	models.ChannelTelegram: {prefix: "tg_team", required: []string{"token"}},
	models.ChannelWechat:   {prefix: "wx_team", required: []string{"bot_token", "baseurl", "ilink_bot_id", "user_id"}},
	models.ChannelLark:     {prefix: "lk_team", required: []string{"tenant_key"}, optional: []string{"tenant_name"}},
	models.ChannelSlack:    {prefix: "sl_team", required: []string{"workspace_id", "bot_token"}, optional: []string{"workspace_name", "bot_user_id"}},
}

// installKeys are the config fields naming the platform account of a
// centralized app's install (unique per channel, by partial index).
var installKeys = map[string]string{models.ChannelLark: "tenant_key", models.ChannelSlack: "workspace_id"}

// InstalledChannel returns the enabled install of a centralized app for a
// platform account (a Lark tenant, a Slack workspace), nil when none.
func InstalledChannel(ctx context.Context, db *gorm.DB, channelType, account string) (*models.TeamChannel, error) {
	key, ok := installKeys[channelType]
	if !ok {
		return nil, fmt.Errorf("%s has no app installs", channelType)
	}
	// The channel type is inlined: a bound parameter would hide the
	// partial index's predicate from a cached plan.
	var ch models.TeamChannel
	err := db.WithContext(ctx).Raw(`SELECT * FROM team_channels WHERE channel_type = '`+channelType+
		`' AND config->>'`+key+`' = ? AND enabled`, account).Scan(&ch).Error
	if err != nil || ch.TeamID == "" {
		return nil, err
	}
	return &ch, nil
}

// ChannelChatID returns the lead's chat id of a channel conversation.
func ChannelChatID(channelType, teamID, rawChatID string) (string, error) {
	spec, ok := channelSpecs[channelType]
	if !ok {
		return "", fmt.Errorf("unknown channel type: %q", channelType)
	}
	return spec.prefix + ":" + teamID + ":" + rawChatID, nil
}

func invalidConfig(msg string) error {
	return xerr.New(http.StatusBadRequest, "InvalidChannelConfig", msg)
}

// validateConfig checks a user-supplied channel config.
func validateConfig(channelType string, cfg map[string]any) error {
	spec, ok := channelSpecs[channelType]
	if !ok {
		return invalidConfig("Unknown channel type: " + channelType)
	}
	for _, k := range spec.required {
		if _, ok := cfg[k].(string); !ok {
			return invalidConfig(fmt.Sprintf("Invalid %s config: field '%s' is required and must be a string", channelType, k))
		}
	}
	for _, k := range spec.optional {
		if v, ok := cfg[k]; ok && v != nil {
			if _, ok := v.(string); !ok {
				return invalidConfig(fmt.Sprintf("Invalid %s config: field '%s' must be a string", channelType, k))
			}
		}
	}
	return nil
}

// ListChannels returns the team's channels.
func ListChannels(ctx context.Context, db *gorm.DB, teamID string) ([]models.TeamChannel, error) {
	rows := []models.TeamChannel{}
	err := db.WithContext(ctx).Where("team_id = ?", teamID).Order("channel_type").Find(&rows).Error
	return rows, err
}

func getChannel(ctx context.Context, tx *gorm.DB, teamID, channelType string, lock bool) (*models.TeamChannel, error) {
	q := tx.WithContext(ctx)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var ch models.TeamChannel
	if err := q.Limit(1).Find(&ch, "team_id = ? AND channel_type = ?", teamID, channelType).Error; err != nil {
		return nil, err
	}
	if ch.TeamID == "" {
		return nil, nil
	}
	return &ch, nil
}

// verificationCode returns a random 4-digit code.
func verificationCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(10000))
	if err != nil {
		return "0000"
	}
	return fmt.Sprintf("%04d", n.Int64())
}

// SetChannel creates or replaces a team channel with a user-supplied
// config and enables it. The team's first channel becomes its default; a
// Telegram channel restarts its verification (pending + a fresh code).
func SetChannel(ctx context.Context, db *gorm.DB, teamID, channelType string, cfg map[string]any, createdBy string) (*models.TeamChannel, error) {
	if err := validateConfig(channelType, cfg); err != nil {
		return nil, err
	}
	ch, err := teams.SetChannel(ctx, db, teamID, channelType, cfg, createdBy)
	if err != nil || channelType != models.ChannelTelegram {
		return ch, err
	}
	return ch, patchTelegramData(ctx, db, teamID, nil, map[string]any{"status": "pending", "verification_code": verificationCode()})
}

// RemoveChannel deletes a team channel with its runtime data and chat
// bindings (so the shared bot stops routing those chats to the team).
func RemoveChannel(ctx context.Context, db *gorm.DB, teamID, channelType string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, table := range []string{"team_channels", "team_channel_data", "team_channel_chats"} {
			if err := tx.Exec("DELETE FROM "+table+" WHERE team_id = ? AND channel_type = ?", teamID, channelType).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// requireEnabledChannel checks the channel exists and is enabled.
func requireEnabledChannel(ctx context.Context, tx *gorm.DB, teamID, channelType, key string) error {
	ch, err := getChannel(ctx, tx, teamID, channelType, false)
	if err != nil {
		return err
	}
	if ch == nil {
		return xerr.New(http.StatusBadRequest, key, fmt.Sprintf("Channel '%s' is not configured for this team", channelType))
	}
	if !ch.Enabled {
		return xerr.New(http.StatusBadRequest, key, fmt.Sprintf("Channel '%s' is not enabled for this team", channelType))
	}
	return nil
}

// SetPushChannel sets the team's push target (channel + chat).
func SetPushChannel(ctx context.Context, db *gorm.DB, teamID, channelType, chatID string) error {
	const key = "InvalidPushChannel"
	if err := requireEnabledChannel(ctx, db, teamID, channelType, key); err != nil {
		return err
	}
	res := db.WithContext(ctx).Model(&models.Team{}).Where("id = ?", teamID).
		Updates(map[string]any{"default_channel": channelType, "default_channel_chat_id": chatID, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return xerr.New(http.StatusBadRequest, key, fmt.Sprintf("Team '%s' not found", teamID))
	}
	return nil
}

// SetPushChannelIfEmpty sets the push target only when the team has none
// and the channel is enabled; it reports whether it was set.
func SetPushChannelIfEmpty(ctx context.Context, db *gorm.DB, teamID, channelType, chatID string) (bool, error) {
	res := db.WithContext(ctx).Exec(`UPDATE teams SET default_channel = ?, default_channel_chat_id = ?
		WHERE id = ? AND default_channel_chat_id IS NULL
		AND EXISTS (SELECT 1 FROM team_channels WHERE team_id = ? AND channel_type = ? AND enabled)`,
		channelType, chatID, teamID, teamID, channelType)
	return res.RowsAffected > 0, res.Error
}

// DefaultChannelChatID returns the lead's chat id of the team's push
// conversation ("" when the team has no push target).
func DefaultChannelChatID(ctx context.Context, db *gorm.DB, teamID string) (string, error) {
	d, err := teams.GetDefaultChannel(ctx, db, teamID)
	if err != nil || d.DefaultChannel == nil || d.DefaultChannelChatID == nil || *d.DefaultChannelChatID == "" {
		return "", err
	}
	return ChannelChatID(*d.DefaultChannel, teamID, *d.DefaultChannelChatID)
}

// newBindToken returns a URL-safe token (also a valid Telegram deep-link
// payload).
func newBindToken() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// bindTokenHash is what lookups match: the token is stored sealed. A
// plain hash suffices for 96 random bits (migration 00012 computes the
// same in SQL).
func bindTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// EnsureBindToken enables a centralized channel for the team and returns
// its bind token, reusing an existing one so the link shown stays stable.
func EnsureBindToken(ctx context.Context, db *gorm.DB, teamID, channelType, createdBy string) (string, error) {
	var token string
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ch, err := getChannel(ctx, tx, teamID, channelType, true)
		if err != nil {
			return err
		}
		if ch != nil {
			if t := ch.ConfigString("bind_token"); t != "" {
				token = t
				if ch.Enabled {
					return nil
				}
				return tx.Model(ch).Updates(map[string]any{"enabled": true, "updated_at": time.Now().UTC()}).Error
			}
		}
		token = newBindToken()
		cfg := models.NewSecretConfig(map[string]any{"bind_token": token, models.BindTokenHashField: bindTokenHash(token)})
		now := time.Now().UTC()
		if ch != nil {
			return tx.Model(ch).Updates(map[string]any{"config": cfg, "enabled": true, "updated_at": now}).Error
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.TeamChannel{TeamID: teamID,
			ChannelType: channelType, Enabled: true, Config: cfg, OwnerID: &createdBy, CreatedBy: createdBy,
			CreatedAt: now, UpdatedAt: now})
		if res.Error != nil || res.RowsAffected > 0 {
			return res.Error
		}
		// A concurrent first connect won: return its token.
		won, err := getChannel(ctx, tx, teamID, channelType, false)
		if err != nil {
			return err
		}
		if won == nil || won.ConfigString("bind_token") == "" {
			return errors.New("concurrent channel setup; retry")
		}
		token = won.ConfigString("bind_token")
		return nil
	})
	return token, err
}

// UpsertChannelConfig stores a trusted install result (Slack/Lark OAuth)
// as the channel config and enables the channel. It skips the per-type
// validation of user-supplied configs.
func UpsertChannelConfig(ctx context.Context, db *gorm.DB, teamID, channelType string, cfg map[string]any, createdBy string) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := takeOverAccount(ctx, tx, teamID, channelType, cfg); err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO team_channels
			(team_id, channel_type, enabled, config, owner_id, created_by, created_at, updated_at)
			VALUES (?, ?, true, ?::jsonb, ?, ?, now(), now())
			ON CONFLICT (team_id, channel_type) DO UPDATE
			SET config = EXCLUDED.config, enabled = true, updated_at = now()`,
			teamID, channelType, models.NewSecretConfig(cfg), createdBy, createdBy).Error
	})
}

// ErrAccountTaken refuses an install of a platform account another team
// has connected.
var ErrAccountTaken = xerr.New(http.StatusConflict, "AccountConnected",
	"This workspace is already connected to another team.")

// takeOverAccount makes room for an install of a centralized app's
// account (one team per account): another team's disabled install of it
// is removed, an enabled one refuses the install.
func takeOverAccount(ctx context.Context, tx *gorm.DB, teamID, channelType string, cfg map[string]any) error {
	key, ok := installKeys[channelType]
	account, _ := cfg[key].(string)
	if !ok || account == "" {
		return nil
	}
	var other models.TeamChannel
	if err := tx.Raw(`SELECT * FROM team_channels WHERE channel_type = '`+channelType+`' AND config->>'`+key+`' = ?
		AND team_id <> ? FOR UPDATE`, account, teamID).Scan(&other).Error; err != nil || other.TeamID == "" {
		return err
	}
	if other.Enabled {
		return ErrAccountTaken
	}
	return RemoveChannel(ctx, tx, other.TeamID, channelType)
}

// BindChannelChat resolves a bind token to its team and binds the chat to
// it; the team's first bound chat becomes its push target. ok is false for
// an unknown token.
func BindChannelChat(ctx context.Context, db *gorm.DB, channelType, chatID string, chatName *string, bindToken string) (teamID string, ok bool, err error) {
	if bindToken == "" {
		return "", false, nil
	}
	var ch models.TeamChannel
	err = db.WithContext(ctx).Where("channel_type = ? AND enabled AND config->>'"+models.BindTokenHashField+"' = ?",
		channelType, bindTokenHash(bindToken)).
		Limit(1).Find(&ch).Error
	if err != nil || ch.TeamID == "" {
		return "", false, err
	}
	// Upsert, so concurrent binds of one chat cannot race into a conflict.
	err = db.WithContext(ctx).Exec(`INSERT INTO team_channel_chats (channel_type, chat_id, team_id, chat_name, created_at)
		VALUES (?, ?, ?, ?, now())
		ON CONFLICT (channel_type, chat_id) DO UPDATE SET team_id = EXCLUDED.team_id, chat_name = EXCLUDED.chat_name`,
		channelType, chatID, ch.TeamID, chatName).Error
	if err != nil {
		return "", false, err
	}
	if _, err := SetPushChannelIfEmpty(ctx, db, ch.TeamID, channelType, chatID); err != nil {
		return "", false, err
	}
	return ch.TeamID, true, nil
}

// ListChannelChats returns the chats bound to the team on a channel.
func ListChannelChats(ctx context.Context, db *gorm.DB, teamID, channelType string) ([]models.TeamChannelChat, error) {
	rows := []models.TeamChannelChat{}
	err := db.WithContext(ctx).Where("team_id = ? AND channel_type = ?", teamID, channelType).
		Order("created_at").Find(&rows).Error
	return rows, err
}

// UnbindChannelChat removes a chat binding the team owns.
func UnbindChannelChat(ctx context.Context, db *gorm.DB, teamID, channelType, chatID string) error {
	return db.WithContext(ctx).Exec(`DELETE FROM team_channel_chats WHERE channel_type = ? AND chat_id = ? AND team_id = ?`,
		channelType, chatID, teamID).Error
}

// TelegramWhitelistEntry is a verified Telegram chat.
type TelegramWhitelistEntry struct {
	ChatID     string  `json:"chat_id"`
	ChatName   *string `json:"chat_name"`
	VerifiedAt string  `json:"verified_at"`
}

// TelegramStatus is the Telegram bot state shown in the channel settings.
type TelegramStatus struct {
	Status           *string                  `json:"status"`
	VerificationCode *string                  `json:"verification_code"`
	BotUsername      *string                  `json:"bot_username"`
	BotName          *string                  `json:"bot_name"`
	Whitelist        []TelegramWhitelistEntry `json:"whitelist"`
}

func getChannelData(ctx context.Context, db *gorm.DB, teamID, channelType string) (*models.TeamChannelData, error) {
	var d models.TeamChannelData
	if err := db.WithContext(ctx).Limit(1).Find(&d, "team_id = ? AND channel_type = ?", teamID, channelType).Error; err != nil {
		return nil, err
	}
	if d.TeamID == "" {
		return nil, nil
	}
	return &d, nil
}

// GetTelegramStatus returns the team's Telegram bot state; malformed data
// reads as an empty status.
func GetTelegramStatus(ctx context.Context, db *gorm.DB, teamID string) (TelegramStatus, error) {
	empty := TelegramStatus{Whitelist: []TelegramWhitelistEntry{}}
	d, err := getChannelData(ctx, db, teamID, models.ChannelTelegram)
	if err != nil || d == nil || len(d.Data.Data) == 0 {
		return empty, err
	}
	b, err := json.Marshal(d.Data.Data)
	if err != nil {
		return empty, nil
	}
	var st TelegramStatus
	if json.Unmarshal(b, &st) != nil {
		return empty, nil
	}
	if st.Whitelist == nil {
		st.Whitelist = []TelegramWhitelistEntry{}
	}
	return st, nil
}

// RemoveTelegramWhitelist drops a chat from the Telegram whitelist, in one
// statement so concurrent bot writes to the data are kept.
func RemoveTelegramWhitelist(ctx context.Context, db *gorm.DB, teamID, chatID string) error {
	return db.WithContext(ctx).Exec(`UPDATE team_channel_data SET data = jsonb_set(data, '{whitelist}', `+whitelistWithout+`)
		WHERE team_id = ? AND channel_type = ? AND jsonb_typeof(data) = 'object'`,
		chatID, teamID, models.ChannelTelegram).Error
}

// whitelistWithout is the Telegram whitelist without the chat bound to the
// first parameter (entries that are not objects are dropped too).
const whitelistWithout = `(SELECT COALESCE(jsonb_agg(e), '[]'::jsonb) FROM jsonb_array_elements(
	CASE WHEN jsonb_typeof(data->'whitelist') = 'array' THEN data->'whitelist' ELSE '[]'::jsonb END) e
	WHERE jsonb_typeof(e) = 'object' AND e->>'chat_id' IS DISTINCT FROM ?::text)`

// patchTelegramData merges patch into the team's Telegram data, missing
// keys coming from defaults (and an empty whitelist).
func patchTelegramData(ctx context.Context, db *gorm.DB, teamID string, defaults, patch map[string]any) error {
	base := map[string]any{"whitelist": []any{}}
	maps.Copy(base, defaults)
	return models.MergeChannelData(ctx, db, teamID, models.ChannelTelegram, base, patch)
}

// MarkTelegramListening records that the team's own bot runs, with its
// identity, keeping the whitelist and the current verification code (a
// fresh code when there is none).
func MarkTelegramListening(ctx context.Context, db *gorm.DB, teamID, botID, username, name string) error {
	return patchTelegramData(ctx, db, teamID, map[string]any{"verification_code": verificationCode()},
		map[string]any{"bot_id": botID, "bot_username": username, "bot_name": name,
			"status": "listening", "status_message": nil})
}

// SetTelegramStatus records a status (an error starting the bot) on the
// team's Telegram data, keeping the rest.
func SetTelegramStatus(ctx context.Context, db *gorm.DB, teamID, status, message string) error {
	return patchTelegramData(ctx, db, teamID, nil, map[string]any{"status": status, "status_message": message})
}

// IsTelegramWhitelisted reports whether a chat passed the team bot's
// verification.
func IsTelegramWhitelisted(ctx context.Context, db *gorm.DB, teamID, chatID string) (bool, error) {
	var ok bool
	err := db.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM team_channel_data
		WHERE team_id = ? AND channel_type = ? AND data->'whitelist' @> jsonb_build_array(jsonb_build_object('chat_id', ?::text)))`,
		teamID, models.ChannelTelegram, chatID).Scan(&ok).Error
	return ok, err
}

// VerifyTelegramChat whitelists a chat that sent the team bot's current
// verification code and rotates the code, in one statement so concurrent
// attempts cannot both use a code. The team's first verified chat becomes
// its push target. ok is false for a wrong code.
func VerifyTelegramChat(ctx context.Context, db *gorm.DB, teamID, chatID, chatName, code string) (ok bool, err error) {
	entry, err := json.Marshal([]map[string]string{{"chat_id": chatID, "chat_name": chatName,
		"verified_at": time.Now().UTC().Format(time.RFC3339)}})
	if err != nil {
		return false, err
	}
	res := db.WithContext(ctx).Exec(`UPDATE team_channel_data SET data = data || jsonb_build_object(
			'whitelist', `+whitelistWithout+` || ?::jsonb, 'verification_code', ?::text)
		WHERE team_id = ? AND channel_type = ? AND jsonb_typeof(data) = 'object'
			AND data->>'verification_code' = ? AND ? <> ''`,
		chatID, string(entry), verificationCode(), teamID, models.ChannelTelegram, code, code)
	if res.Error != nil || res.RowsAffected == 0 {
		return false, res.Error
	}
	_, err = SetPushChannelIfEmpty(ctx, db, teamID, models.ChannelTelegram, chatID)
	return true, err
}
