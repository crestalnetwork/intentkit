package models

import (
	"context"
	"errors"
	"time"

	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

// TeamLLMKey maps the team_llm_keys table: a team's own API key for a BYOK
// provider (llm.BYOKProvider). The team's agents run catalog models on it.
type TeamLLMKey struct {
	TeamID   string `gorm:"primaryKey"`
	Provider string `gorm:"primaryKey"`
	// APIKey must never reach API responses or logs.
	APIKey    Secret
	UpdatedBy string
	CreatedAt time.Time `gorm:"autoCreateTime:false;default:now()"`
	UpdatedAt time.Time `gorm:"autoUpdateTime:false;default:now()"`
}

// TableName implements gorm's Tabler.
func (TeamLLMKey) TableName() string { return "team_llm_keys" }

// ListTeamLLMKeys returns a team's keys.
func ListTeamLLMKeys(ctx context.Context, db *gorm.DB, teamID string) ([]TeamLLMKey, error) {
	var rows []TeamLLMKey
	err := db.WithContext(ctx).Where("team_id = ?", teamID).Order("provider").Find(&rows).Error
	return rows, err
}

// TeamLLMKeyProviders returns the providers a team has keys for, without
// reading (and decrypting) the keys.
func TeamLLMKeyProviders(ctx context.Context, db *gorm.DB, teamID string) ([]string, error) {
	var out []string
	err := db.WithContext(ctx).Model(&TeamLLMKey{}).Where("team_id = ?", teamID).Pluck("provider", &out).Error
	return out, err
}

// GetTeamLLMKey returns a team's key for provider, or nil.
func GetTeamLLMKey(ctx context.Context, db *gorm.DB, teamID, provider string) (*TeamLLMKey, error) {
	var k TeamLLMKey
	err := db.WithContext(ctx).Where("team_id = ? AND provider = ?", teamID, provider).Take(&k).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &k, nil
}

// SaveTeamLLMKey sets a team's key for a provider, replacing an existing one.
// The statement is not logged: failed and slow statements are logged with
// their values, which would include the key.
func SaveTeamLLMKey(ctx context.Context, db *gorm.DB, k *TeamLLMKey) error {
	now := time.Now().UTC()
	k.CreatedAt, k.UpdatedAt = now, now
	return db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard}).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "team_id"}, {Name: "provider"}},
		DoUpdates: clause.AssignmentColumns([]string{"api_key", "updated_by", "updated_at"}),
	}).Create(k).Error
}

// DeleteTeamLLMKey removes a team's key for provider and reports whether
// there was one.
func DeleteTeamLLMKey(ctx context.Context, db *gorm.DB, teamID, provider string) (bool, error) {
	res := db.WithContext(ctx).Where("team_id = ? AND provider = ?", teamID, provider).Delete(&TeamLLMKey{})
	return res.RowsAffected > 0, res.Error
}

// CountAgentsByModel counts a team's live agents per model id.
func CountAgentsByModel(ctx context.Context, db *gorm.DB, teamID string) (map[string]int, error) {
	var rows []struct {
		Model string
		N     int
	}
	err := db.WithContext(ctx).Model(&Agent{}).Select("model, count(*) AS n").
		Where("team_id = ? AND archived_at IS NULL", teamID).Group("model").Scan(&rows).Error
	out := make(map[string]int, len(rows))
	for _, r := range rows {
		out[r.Model] = r.N
	}
	return out, err
}

// BYOKUsage maps byok_usage: one model call on a team's own key.
type BYOKUsage struct {
	MessageID         string `gorm:"primaryKey"`
	TeamID            string
	AgentID           string
	Provider          string
	Model             string
	InputTokens       int64
	CachedInputTokens int64
	OutputTokens      int64
	// CostUSD is the call at the catalog's list price: what the provider
	// is expected to bill, not what it billed.
	CostUSD   decimal.Decimal `gorm:"column:cost_usd"`
	CreatedAt time.Time       `gorm:"autoCreateTime:false;default:now()"`
}

// TableName implements gorm's Tabler.
func (BYOKUsage) TableName() string { return "byok_usage" }

// RecordBYOKUsage stores a call once: a replayed message id is ignored.
func RecordBYOKUsage(ctx context.Context, db *gorm.DB, u *BYOKUsage) error {
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now().UTC()
	}
	return db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(u).Error
}

// BYOKUsageTotal sums a team's calls on one model.
type BYOKUsageTotal struct {
	Provider          string          `json:"provider"`
	Model             string          `json:"model"`
	Calls             int64           `json:"calls"`
	InputTokens       int64           `json:"input_tokens"`
	CachedInputTokens int64           `json:"cached_input_tokens"`
	OutputTokens      int64           `json:"output_tokens"`
	CostUSD           decimal.Decimal `gorm:"column:cost_usd" json:"cost_usd"`
}

// SumBYOKUsage totals a team's calls since a time per model, costliest
// first.
func SumBYOKUsage(ctx context.Context, db *gorm.DB, teamID string, since time.Time) ([]BYOKUsageTotal, error) {
	rows := []BYOKUsageTotal{}
	err := db.WithContext(ctx).Model(&BYOKUsage{}).
		Select(`provider, model, count(*) AS calls, sum(input_tokens) AS input_tokens,
			sum(cached_input_tokens) AS cached_input_tokens, sum(output_tokens) AS output_tokens,
			sum(cost_usd) AS cost_usd`).
		Where("team_id = ? AND created_at >= ?", teamID, since).
		Group("provider, model").Order("cost_usd DESC, calls DESC, model").Scan(&rows).Error
	return rows, err
}

// DeleteBYOKUsageBefore drops the calls recorded before a time.
func DeleteBYOKUsageBefore(ctx context.Context, db *gorm.DB, before time.Time) (int64, error) {
	res := db.WithContext(ctx).Where("created_at < ?", before).Delete(&BYOKUsage{})
	return res.RowsAffected, res.Error
}
