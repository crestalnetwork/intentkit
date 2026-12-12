package morpho

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"golang.org/x/sync/errgroup"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// vaultAsset reads the underlying token of a vault.
func vaultAsset(ctx context.Context, c wallets.Client, vault common.Address) (common.Address, error) {
	out, err := wallets.Call(ctx, c, vault, vaultABI, "asset")
	if err != nil {
		return common.Address{}, err
	}
	return out[0].(common.Address), nil
}

// vaultUint reads a uint256 view of a vault.
func vaultUint(ctx context.Context, c wallets.Client, vault common.Address, method string, args ...any) (*big.Int, error) {
	out, err := wallets.Call(ctx, c, vault, vaultABI, method, args...)
	if err != nil {
		return nil, err
	}
	return out[0].(*big.Int), nil
}

// vaultMove is a deposit or withdrawal resolved on the wallet's network.
type vaultMove struct {
	vault, receiver, asset common.Address
	amount                 *big.Int
}

// openVault resolves the vault, receiver, underlying asset and amount of a
// deposit or withdrawal.
func openVault(ctx context.Context, w wallets.Wallet, vaultAddress, receiver, assets string) (vaultMove, error) {
	var m vaultMove
	if err := checkNetwork(w.Network().ID); err != nil {
		return m, err
	}
	var err error
	if m.vault, err = wallets.ParseAddress(vaultAddress); err != nil {
		return m, err
	}
	if m.receiver, err = wallets.ParseAddress(receiver); err != nil {
		return m, err
	}
	if m.asset, err = vaultAsset(ctx, w.Client(), m.vault); err != nil {
		return m, err
	}
	info, err := lending.TokenInfo(ctx, w.Client(), w.Network().ChainID, m.asset)
	if err != nil {
		return m, err
	}
	m.amount, err = onchain.ParseAmount(assets, info.Decimals)
	return m, err
}

type depositInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	VaultAddress  string `json:"vault_address" description:"Morpho Vault address"`
	TokenAddress  string `json:"token_address" description:"Token contract address to deposit"`
	Assets        string `json:"assets" description:"Amount in whole units (e.g. '1' for 1 WETH)"`
	Receiver      string `json:"receiver" description:"Address to receive vault shares"`
}

func (in depositInput) Wallet() string { return in.WalletAddress }

var deposit = lending.SigningTool(tool.Spec{
	Name:  "morpho_deposit",
	Title: "Vault Deposit",
	Description: "Deposit assets into a Morpho Vault. Provide token_address as a contract address. " +
		"Use exact amounts in whole units; do not convert.",
}, "error depositing to Morpho Vault", doDeposit)

func doDeposit(ctx context.Context, w wallets.Wallet, in depositInput) (string, error) {
	token, err := wallets.ParseAddress(in.TokenAddress)
	if err != nil {
		return "", err
	}
	m, err := openVault(ctx, w, in.VaultAddress, in.Receiver, in.Assets)
	if err != nil {
		return "", err
	}
	if m.asset != token {
		return "", fmt.Errorf("token %s is not the asset of vault %s (%s)", token.Hex(), m.vault.Hex(), m.asset.Hex())
	}
	if err := lending.EnsureAllowance(ctx, w, token, m.vault, m.amount); err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, m.vault, vaultABI, "deposit", m.amount, m.receiver)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Deposited %s to Morpho Vault %s\nReceiver: %s\nTransaction hash: %s",
		in.Assets, in.VaultAddress, in.Receiver, h.Hex()), nil
}

type withdrawInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	VaultAddress  string `json:"vault_address" description:"Morpho Vault address"`
	Assets        string `json:"assets" description:"Amount in whole units (e.g. '1' for 1 WETH)"`
	Receiver      string `json:"receiver" description:"Address to receive withdrawn assets"`
}

func (in withdrawInput) Wallet() string { return in.WalletAddress }

var withdraw = lending.SigningTool(tool.Spec{
	Name:        "morpho_withdraw",
	Title:       "Vault Withdraw",
	Description: "Withdraw assets from a Morpho Vault. Ensure sufficient vault shares. Amount in whole units.",
}, "error withdrawing from Morpho Vault", doWithdraw)

func doWithdraw(ctx context.Context, w wallets.Wallet, in withdrawInput) (string, error) {
	m, err := openVault(ctx, w, in.VaultAddress, in.Receiver, in.Assets)
	if err != nil {
		return "", err
	}
	// The wallet owns the shares; the receiver only gets the assets.
	h, err := lending.Exec(ctx, w, m.vault, vaultABI, "withdraw", m.amount, m.receiver, w.Address())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Withdrawn %s from Morpho Vault %s\nReceiver: %s\nTransaction hash: %s",
		in.Assets, in.VaultAddress, in.Receiver, h.Hex()), nil
}

// defaultNetwork is the network get_vault_data queries when none is named.
const defaultNetwork = "base-mainnet"

type vaultDataInput struct {
	VaultAddress string `json:"vault_address" description:"MetaMorpho Vault contract address"`
	NetworkID    string `json:"network_id,omitempty" description:"Network to query: base-mainnet or base-sepolia"`
}

var getVaultData = lending.TextTool(tool.Spec{
	Name:  "morpho_get_vault_data",
	Title: "Vault Data",
	Description: "Get MetaMorpho Vault info: total assets, total shares, " +
		"share price, and underlying asset token. " +
		"Provide the vault contract address.",
	Parallel: true,
}, "failed to get vault data", func(ctx context.Context, in vaultDataInput) (string, error) {
	id := cmp.Or(strings.TrimSpace(in.NetworkID), defaultNetwork)
	if err := checkNetwork(id); err != nil {
		return "", err
	}
	c, n, err := lending.NetworkClient(ctx, id)
	if err != nil {
		return "", err
	}
	return vaultData(ctx, c, n, in.VaultAddress)
})

// oneShare is one MetaMorpho share (18 decimals).
var oneShare = big.NewInt(1e18)

func vaultData(ctx context.Context, c wallets.Client, n *wallets.Network, vaultAddress string) (string, error) {
	vault, err := wallets.ParseAddress(vaultAddress)
	if err != nil {
		return "", err
	}
	var (
		totalAssets, totalSupply, perShare *big.Int
		asset                              common.Address
		info                               lending.Token
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		totalAssets, err = vaultUint(gctx, c, vault, "totalAssets")
		return err
	})
	g.Go(func() (err error) {
		totalSupply, err = vaultUint(gctx, c, vault, "totalSupply")
		return err
	})
	g.Go(func() (err error) {
		// Unused when the vault has no shares; reading it in this wave
		// saves a round trip otherwise.
		perShare, err = vaultUint(gctx, c, vault, "convertToAssets", oneShare)
		return err
	})
	g.Go(func() (err error) {
		if asset, err = vaultAsset(gctx, c, vault); err != nil {
			return err
		}
		info, err = lending.TokenInfo(gctx, c, n.ChainID, asset)
		return err
	})
	if err := g.Wait(); err != nil {
		return "", err
	}
	price := "1"
	if totalSupply.Sign() > 0 {
		price = wallets.FormatUnits(perShare, info.Decimals)
	}
	return fmt.Sprintf("**MetaMorpho Vault Data**\n"+
		"Vault: %s\n"+
		"Underlying Asset: %s (%s)\n"+
		"Total Assets: %s %s\n"+
		"Total Shares: %s\n"+
		"Share Price: 1 share = %s %s\n"+
		"Network: %s",
		vaultAddress, info.Symbol, asset.Hex(),
		wallets.FormatUnits(totalAssets, info.Decimals), info.Symbol,
		wallets.FormatUnits(totalSupply, 18),
		price, info.Symbol, n.ID), nil
}
