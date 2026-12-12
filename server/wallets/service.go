package wallets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/hack-fan/x/xerr"
	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

func configKeys(env *tool.Env) config.ToolKeys {
	if env.Config == nil {
		return config.ToolKeys{}
	}
	return env.Config.Tools
}

// CreateInput provisions a team wallet.
type CreateInput struct {
	Name     string
	Provider string
	// NetworkID defaults to base-mainnet.
	NetworkID string
	// ReadonlyAddress is the watched address (readonly wallets only).
	ReadonlyAddress string
	// WeeklySpendingLimit in USDC (safe wallets only).
	WeeklySpendingLimit *float64
}

var (
	errWalletNotFound  = xerr.New(http.StatusNotFound, "WalletNotFound", "Wallet not found")
	errWalletNameTaken = func(name string) error {
		return xerr.New(http.StatusBadRequest, "WalletNameTaken", fmt.Sprintf("The team already has a wallet named '%s'.", name))
	}
)

// Create provisions a wallet with the provider and stores it for the team.
// createdBy anchors Privy key quorums for privy and safe wallets.
func (m *Manager) Create(ctx context.Context, teamID, createdBy string, in CreateInput) (*models.TeamWallet, error) {
	if strings.TrimSpace(in.Name) == "" {
		return nil, xerr.New(http.StatusBadRequest, "InvalidWalletName", "Wallet name must not be empty.")
	}
	if !slices.Contains(models.WalletProviders, in.Provider) {
		return nil, xerr.New(http.StatusBadRequest, "UnsupportedWalletProvider", fmt.Sprintf(
			"Wallet provider '%s' is not supported. Supported providers: %s.", in.Provider, strings.Join(models.WalletProviders, ", ")))
	}
	networkID := in.NetworkID
	if networkID == "" {
		networkID = models.DefaultNetworkID
	}
	n, err := m.Network(networkID)
	if err != nil {
		return nil, err
	}
	// Check the name before provisioning anything remote: a clash found
	// only at insert time would orphan the provider's wallet.
	if taken, err := models.TeamWalletNameTaken(ctx, m.db, teamID, in.Name); err != nil {
		return nil, err
	} else if taken {
		return nil, errWalletNameTaken(in.Name)
	}
	w := &models.TeamWallet{
		ID: models.NewID(), TeamID: teamID, Name: in.Name, WalletProvider: in.Provider,
		DefaultNetworkID: &n.ID, CreatedBy: createdBy,
	}
	switch in.Provider {
	case models.WalletProviderCDP:
		err = m.provisionCDP(ctx, w)
	case models.WalletProviderNative:
		err = provisionNative(w, n)
	case models.WalletProviderReadonly:
		err = provisionReadonly(w, in.ReadonlyAddress)
	default:
		err = m.provisionPrivy(ctx, w, n, in.WeeklySpendingLimit)
	}
	if err != nil {
		return nil, err
	}
	if err := models.CreateTeamWallet(ctx, m.db, w); err != nil {
		if errors.Is(err, models.ErrWalletNameTaken) {
			return nil, errWalletNameTaken(in.Name)
		}
		return nil, err
	}
	return w, nil
}

func (m *Manager) provisionCDP(ctx context.Context, w *models.TeamWallet) error {
	if m.cdp == nil {
		return errCDPNotConfigured
	}
	addr, err := m.cdp.createAccount(ctx, w.ID)
	if err != nil {
		return err
	}
	a := addr.Hex()
	w.EVMWalletAddress = &a
	return nil
}

func provisionNative(w *models.TeamWallet, n *Network) error {
	p, err := newNativePayload(n.ID)
	if err != nil {
		return err
	}
	return setPayload(w, p.Address, p)
}

func provisionReadonly(w *models.TeamWallet, address string) error {
	if strings.TrimSpace(address) == "" {
		return xerr.New(http.StatusBadRequest, "ReadonlyAddressRequired", "readonly_address is required for readonly wallets.")
	}
	addr, err := ParseAddress(address)
	if err != nil {
		return err
	}
	a := addr.Hex()
	w.EVMWalletAddress = &a
	return nil
}

// provisionPrivy creates a Privy server wallet owned by a key quorum of the
// creating Privy user plus the server's authorization keys; safe wallets
// then deploy a Safe owned by it.
func (m *Manager) provisionPrivy(ctx context.Context, w *models.TeamWallet, n *Network, weeklyLimit *float64) error {
	if m.privy == nil {
		return errPrivyNotConfigured
	}
	privyUser, err := m.privyOwner(ctx, w.TeamID, w.CreatedBy)
	if err != nil {
		return err
	}
	quorum, err := m.privy.createKeyQuorum(ctx, []string{privyUser}, m.privy.publicKeys(), 1, "intentkit:wallet:"+w.ID)
	if err != nil {
		return err
	}
	pw, err := m.privy.createWallet(ctx, quorum)
	if err != nil {
		return err
	}
	payload := privyPayload{PrivyWalletID: pw.ID, PrivyWalletAddress: pw.Address, OwnerKeyQuorumID: quorum,
		NetworkID: n.ID, Provider: w.WalletProvider}
	if w.WalletProvider == models.WalletProviderPrivy {
		payload.Status = "created"
		return setPayload(w, pw.Address, payload)
	}

	var limit *decimal.Decimal
	if weeklyLimit != nil {
		if *weeklyLimit < 0 {
			return xerr.New(http.StatusBadRequest, "InvalidSpendingLimit", "Spending limit must be greater than or equal to 0.")
		}
		d := decimal.NewFromFloat(*weeklyLimit)
		limit = &d
	}
	c, _, err := m.Client(ctx, n.ID)
	if err != nil {
		return err
	}
	owner := common.HexToAddress(pw.Address)
	release, err := m.lockSafe(ctx, n, predictSafeAddress(n, owner, safeSaltNonce(pw.ID)))
	if err != nil {
		return err
	}
	defer release()
	d, err := deploySafe(ctx, liveSafe{m: m, net: n, c: c, walletID: pw.ID}, n, pw.ID, owner, limit)
	if err != nil {
		return err
	}
	payload.SmartWalletAddress, payload.ChainID, payload.SaltNonce, payload.DeploymentInfo = d.SafeAddress, n.ChainID, d.SaltNonce, d
	w.WeeklySpendingLimit = weeklyLimit
	return setPayload(w, d.SafeAddress, payload)
}

// setPayload stores a wallet's address and provider payload.
func setPayload(w *models.TeamWallet, address string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	w.EVMWalletAddress, w.WalletData = &address, models.Secret(data)
	return nil
}

// privyOwner picks the Privy user anchoring a wallet's key quorum: the
// creator when Privy-authenticated, else the team owner.
func (m *Manager) privyOwner(ctx context.Context, teamID, createdBy string) (string, error) {
	if strings.HasPrefix(createdBy, "did:privy:") {
		return createdBy, nil
	}
	owner, err := models.TeamOwner(ctx, m.db, teamID)
	if err != nil && !errors.Is(err, models.ErrNotFound) {
		return "", err
	}
	if strings.HasPrefix(owner, "did:privy:") {
		return owner, nil
	}
	return "", xerr.New(http.StatusBadRequest, "PrivyUserIdMissing",
		"Privy/Safe wallets require a Privy-authenticated user (did:privy:...) as creator or team owner.")
}

// Update renames a wallet and/or changes its default network. Safe and
// Privy wallets are bound to the chain they were created on.
func (m *Manager) Update(ctx context.Context, teamID, walletID string, name, networkID *string) (*models.TeamWallet, error) {
	w, err := models.GetTeamWalletForTeam(ctx, m.db, walletID, teamID)
	if errors.Is(err, models.ErrNotFound) {
		return nil, errWalletNotFound
	}
	if err != nil {
		return nil, err
	}
	updates := map[string]any{}
	if name != nil {
		updates["name"] = *name
	}
	if networkID != nil && *networkID != w.Network() {
		if w.WalletProvider == models.WalletProviderSafe || w.WalletProvider == models.WalletProviderPrivy {
			return nil, xerr.New(http.StatusBadRequest, "WalletNetworkImmutable",
				"Safe and Privy smart wallets are deployed on a single chain; their network cannot be changed after creation.")
		}
		n, err := m.Network(*networkID)
		if err != nil {
			return nil, err
		}
		updates["default_network_id"] = n.ID
	}
	if len(updates) == 0 {
		return w, nil
	}
	out, err := models.UpdateTeamWallet(ctx, m.db, walletID, updates)
	switch {
	case errors.Is(err, models.ErrWalletNameTaken) && name != nil:
		return nil, errWalletNameTaken(*name)
	case errors.Is(err, models.ErrNotFound):
		return nil, errWalletNotFound
	}
	return out, err
}

// Delete removes a team wallet. Deleting the team's last wallet is refused
// while live agents of the team have wallet toolsets enabled, since those
// require a wallet. Funds are not swept.
func (m *Manager) Delete(ctx context.Context, teamID, walletID string) error {
	if _, err := models.GetTeamWalletForTeam(ctx, m.db, walletID, teamID); errors.Is(err, models.ErrNotFound) {
		return errWalletNotFound
	} else if err != nil {
		return err
	}
	count, err := models.CountTeamWallets(ctx, m.db, teamID)
	if err != nil {
		return err
	}
	if count <= 1 {
		blocking, err := m.walletAgents(ctx, teamID)
		if err != nil {
			return err
		}
		if len(blocking) > 0 {
			return xerr.New(http.StatusConflict, "WalletRequiredByAgents",
				"Cannot delete the team's last wallet: these agents have wallet-operating tools configured: "+
					strings.Join(blocking[:min(5, len(blocking))], ", "))
		}
	}
	return models.DeleteTeamWallet(ctx, m.db, walletID)
}

// walletAgents names the team's live agents with a wallet toolset enabled.
// Teamless agents belong to the system team.
func (m *Manager) walletAgents(ctx context.Context, teamID string) ([]string, error) {
	q := m.db.WithContext(ctx).Model(&models.Agent{}).Select("id", "name", "toolsets").
		Where("archived_at IS NULL AND toolsets IS NOT NULL")
	if teamID == models.SystemID {
		q = q.Where("team_id = ? OR team_id IS NULL", teamID)
	} else {
		q = q.Where("team_id = ?", teamID)
	}
	var agents []models.Agent
	if err := q.Order("created_at").Find(&agents).Error; err != nil {
		return nil, err
	}
	var names []string
	for _, a := range agents {
		if slices.ContainsFunc(a.Toolsets.Data, func(n string) bool {
			ts, ok := tool.Get(n)
			return ok && ts.Wallet
		}) {
			names = append(names, a.DisplayName())
		}
	}
	return names, nil
}

// SetSpendingLimit sets a token spending limit on a team's Safe wallet.
func (m *Manager) SetSpendingLimit(ctx context.Context, teamID, walletID, tokenAddress string, limit decimal.Decimal) (*SpendingLimitResult, error) {
	w, err := models.GetTeamWalletForTeam(ctx, m.db, walletID, teamID)
	if errors.Is(err, models.ErrNotFound) {
		return nil, errWalletNotFound
	}
	if err != nil {
		return nil, err
	}
	if w.WalletProvider != models.WalletProviderSafe {
		return nil, xerr.New(http.StatusBadRequest, "SafeWalletRequired", "Token spending limits can only be set on Safe wallets.")
	}
	token, err := ParseAddress(tokenAddress)
	if err != nil {
		return nil, err
	}
	p, err := m.safePayload(w)
	if err != nil {
		return nil, err
	}
	c, n, err := m.Client(ctx, w.Network())
	if err != nil {
		return nil, err
	}
	safe := common.HexToAddress(p.SmartWalletAddress)
	release, err := m.lockSafe(ctx, n, safe)
	if err != nil {
		return nil, err
	}
	defer release()
	// The weekly_spending_limit column keeps the USDC limit chosen at
	// creation; per-token limits live on chain only. Setting a token's
	// limit again overwrites it.
	return setSpendingLimit(ctx, liveSafe{m: m, net: n, c: c, walletID: p.PrivyWalletID}, n, spendingLimit{
		Safe: safe, Owner: common.HexToAddress(p.PrivyWalletAddress), Token: token, Limit: limit, ResetMinutes: weekMinutes,
	})
}
