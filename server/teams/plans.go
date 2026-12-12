package teams

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"gorm.io/gorm"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// freePlanNetWorthUSD is the wallet value above which an EVM signup earns
// the free plan.
const freePlanNetWorthUSD = 20.0

// SetPlan sets a team's plan.
func SetPlan(ctx context.Context, db *gorm.DB, teamID, plan string) error {
	return db.WithContext(ctx).Model(&models.Team{}).Where("id = ?", teamID).
		Updates(map[string]any{"plan": plan, "updated_at": time.Now().UTC()}).Error
}

// InitialPlan decides the plan of a newly created team: only the first
// team a user creates can start on the free plan, which a Google signup or
// an EVM wallet worth more than $20 earns. signup reports the creator's
// linked identities and netWorth values a wallet; both are called only
// for a first team. Created teams are counted, not owned ones, so
// transferring a team away does not reopen the free plan.
func InitialPlan(ctx context.Context, db *gorm.DB, userID string,
	signup func(ctx context.Context) (hasGoogle bool, evmAddress string),
	netWorth func(ctx context.Context, address string) float64) (string, error) {
	var n int64
	if err := db.WithContext(ctx).Model(&models.Team{}).Where("created_by = ?", userID).Count(&n).Error; err != nil {
		return "", err
	}
	if n > 1 {
		return models.PlanNone, nil
	}
	hasGoogle, evm := signup(ctx)
	if hasGoogle || evm != "" && netWorth(ctx, evm) > freePlanNetWorthUSD {
		return models.PlanFree, nil
	}
	return models.PlanNone, nil
}

// UpgradeFirstTeam moves the first team a user created from no plan to the
// free plan (after the user links Google). It reports whether it changed.
func UpgradeFirstTeam(ctx context.Context, db *gorm.DB, userID string) (bool, error) {
	res := db.WithContext(ctx).Exec(`UPDATE teams SET plan = ?, updated_at = now()
		WHERE id = (SELECT id FROM teams WHERE created_by = ? ORDER BY created_at, id LIMIT 1) AND plan = ?`,
		models.PlanFree, userID, models.PlanNone)
	return res.RowsAffected > 0, res.Error
}

// moralisBaseURL is the Moralis EVM API; a variable for tests.
var moralisBaseURL = "https://deep-index.moralis.io/api/v2.2"

// WalletNetWorth returns a wallet's total USD value on Ethereum, Base,
// Arbitrum and BNB Chain via Moralis (0 without a key).
func WalletNetWorth(ctx context.Context, hc *http.Client, apiKey, address string) (float64, error) {
	if apiKey == "" {
		return 0, nil
	}
	var out struct {
		Total json.Number `json:"total_networth_usd"`
	}
	err := tool.DoJSONWith(ctx, hc, tool.Request{
		URL: moralisBaseURL + "/wallets/" + url.PathEscape(address) + "/net-worth",
		Query: url.Values{"exclude_spam": {"true"}, "exclude_unverified_contracts": {"true"},
			"chains": {"eth", "base", "arbitrum", "bsc"}},
		Headers: map[string]string{"X-API-Key": apiKey},
		Timeout: 15 * time.Second,
	}, &out)
	if err != nil || out.Total == "" {
		return 0, err
	}
	return out.Total.Float64()
}
