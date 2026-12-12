package models

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
)

// Team wallet providers.
const (
	WalletProviderCDP      = "cdp"
	WalletProviderNative   = "native"
	WalletProviderReadonly = "readonly"
	WalletProviderSafe     = "safe"
	WalletProviderPrivy    = "privy"
)

// WalletProviders lists the supported team wallet providers.
var WalletProviders = []string{
	WalletProviderCDP, WalletProviderNative, WalletProviderReadonly, WalletProviderSafe, WalletProviderPrivy,
}

// DefaultNetworkID is the network of a wallet without an explicit default.
const DefaultNetworkID = "base-mainnet"

// ErrWalletNameTaken is returned when a team already has a wallet with the
// name (ix_team_wallets_team_name).
var ErrWalletNameTaken = errors.New("wallet name taken")

// TeamWallet maps the team_wallets table: one crypto wallet owned by a team.
// Agents never own wallets; a tool call names the team wallet it uses by
// address.
type TeamWallet struct {
	ID               string  `gorm:"primaryKey" json:"id"`
	TeamID           string  `json:"team_id"`
	Name             string  `json:"name"`
	WalletProvider   string  `json:"wallet_provider"`
	DefaultNetworkID *string `gorm:"column:default_network_id" json:"default_network_id"`
	// EVMWalletAddress is the Safe address for safe wallets.
	EVMWalletAddress    *string `gorm:"column:evm_wallet_address" json:"evm_wallet_address"`
	SolanaWalletAddress *string `gorm:"column:solana_wallet_address" json:"solana_wallet_address"`
	// WalletData is the provider payload (private keys, Privy ids). It must
	// never reach API responses or logs.
	WalletData          Secret    `gorm:"column:wallet_data" json:"-"`
	WeeklySpendingLimit *float64  `json:"weekly_spending_limit"`
	CreatedBy           string    `json:"created_by"`
	CreatedAt           time.Time `gorm:"autoCreateTime:false;default:now()" json:"created_at"`
	UpdatedAt           time.Time `gorm:"autoUpdateTime:false;default:now()" json:"updated_at"`
}

// TableName implements gorm's Tabler.
func (TeamWallet) TableName() string { return "team_wallets" }

// Network returns the wallet's effective network for on-chain operations.
func (w *TeamWallet) Network() string {
	if w.DefaultNetworkID != nil && *w.DefaultNetworkID != "" {
		return *w.DefaultNetworkID
	}
	return DefaultNetworkID
}

// Address returns the EVM address, or "" when the wallet has none.
func (w *TeamWallet) Address() string {
	if w.EVMWalletAddress == nil {
		return ""
	}
	return *w.EVMWalletAddress
}

// DecodeWalletData unmarshals the provider payload into v. It reports false
// when the wallet has no payload.
func (w *TeamWallet) DecodeWalletData(v any) (bool, error) {
	if w.WalletData == "" {
		return false, nil
	}
	return true, json.Unmarshal([]byte(w.WalletData), v)
}

// GetTeamWallet loads a wallet by id.
func GetTeamWallet(ctx context.Context, db *gorm.DB, id string) (*TeamWallet, error) {
	var w TeamWallet
	if err := db.WithContext(ctx).Take(&w, "id = ?", id).Error; err != nil {
		return nil, notFound(err)
	}
	return &w, nil
}

// GetTeamWalletForTeam loads a wallet only when it belongs to teamID; a
// wallet of another team reads as ErrNotFound.
func GetTeamWalletForTeam(ctx context.Context, db *gorm.DB, id, teamID string) (*TeamWallet, error) {
	var w TeamWallet
	if err := db.WithContext(ctx).Take(&w, "id = ? AND team_id = ?", id, teamID).Error; err != nil {
		return nil, notFound(err)
	}
	return &w, nil
}

// ListTeamWallets returns a team's wallets, oldest first, without their
// provider payloads.
func ListTeamWallets(ctx context.Context, db *gorm.DB, teamID string) ([]TeamWallet, error) {
	rows := []TeamWallet{}
	err := db.WithContext(ctx).Omit("wallet_data").Where("team_id = ?", teamID).Order("created_at, id").Find(&rows).Error
	return rows, err
}

// CountTeamWallets returns how many wallets a team owns.
func CountTeamWallets(ctx context.Context, db *gorm.DB, teamID string) (int64, error) {
	var n int64
	err := db.WithContext(ctx).Model(&TeamWallet{}).Where("team_id = ?", teamID).Count(&n).Error
	return n, err
}

// GetTeamWalletByAddress resolves a team's wallet by EVM address, case
// insensitively. It always reads the database: the hot path of signing
// tools must never act on a stale row.
func GetTeamWalletByAddress(ctx context.Context, db *gorm.DB, teamID, address string) (*TeamWallet, error) {
	if address == "" {
		return nil, ErrNotFound
	}
	var w TeamWallet
	err := db.WithContext(ctx).Where("team_id = ? AND lower(evm_wallet_address) = lower(?)", teamID, address).
		Order("created_at").Take(&w).Error
	if err != nil {
		return nil, notFound(err)
	}
	return &w, nil
}

// CreateTeamWallet inserts w; a duplicate name in the team yields
// ErrWalletNameTaken.
func CreateTeamWallet(ctx context.Context, db *gorm.DB, w *TeamWallet) error {
	if w.ID == "" {
		w.ID = NewID()
	}
	now := time.Now().UTC()
	w.CreatedAt, w.UpdatedAt = now, now
	err := db.WithContext(ctx).Create(w).Error
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return ErrWalletNameTaken
	}
	return err
}

// TeamWalletNameTaken reports whether the team already has a wallet named
// name.
func TeamWalletNameTaken(ctx context.Context, db *gorm.DB, teamID, name string) (bool, error) {
	var n int64
	err := db.WithContext(ctx).Model(&TeamWallet{}).Where("team_id = ? AND name = ?", teamID, name).Count(&n).Error
	return n > 0, err
}

// UpdateTeamWallet applies column updates (name, default_network_id, ...)
// to a wallet and returns the updated row. A duplicate name yields
// ErrWalletNameTaken.
func UpdateTeamWallet(ctx context.Context, db *gorm.DB, id string, updates map[string]any) (*TeamWallet, error) {
	cols := make(map[string]any, len(updates)+1)
	for k, v := range updates {
		cols[k] = v
	}
	cols["updated_at"] = time.Now().UTC()
	res := db.WithContext(ctx).Model(&TeamWallet{}).Where("id = ?", id).Updates(cols)
	if errors.Is(res.Error, gorm.ErrDuplicatedKey) {
		return nil, ErrWalletNameTaken
	}
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrNotFound
	}
	return GetTeamWallet(ctx, db, id)
}

// DeleteTeamWallet removes a wallet row.
func DeleteTeamWallet(ctx context.Context, db *gorm.DB, id string) error {
	return db.WithContext(ctx).Delete(&TeamWallet{}, "id = ?", id).Error
}
