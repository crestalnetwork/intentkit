package aavev3

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// defaultNetwork is the market queried when get_reserve_data names none.
const defaultNetwork = "base-mainnet"

type accountInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	UserAddress   string `json:"user_address,omitempty" description:"Address to query. Defaults to the wallet_address argument."`
}

func (in accountInput) Wallet() string { return in.WalletAddress }

var getUserAccountData = lending.ReadTool(tool.Spec{
	Name:  "aave_v3_get_user_account_data",
	Title: "Get Account Data",
	Description: "Get Aave V3 account overview: total collateral, total debt, " +
		"available borrows, health factor, and LTV.",
}, "failed to get account data", accountData)

func accountData(ctx context.Context, c wallets.Client, n *wallets.Network, in accountInput) (string, error) {
	dep, err := deploymentOf(n.ID)
	if err != nil {
		return "", err
	}
	user, err := wallets.ParseAddress(cmp.Or(strings.TrimSpace(in.UserAddress), in.WalletAddress))
	if err != nil {
		return "", err
	}
	out, err := wallets.Call(ctx, c, dep.pool, poolABI, "getUserAccountData", user)
	if err != nil {
		return "", err
	}
	v := bigs(out)
	return fmt.Sprintf("**Aave V3 Account Data** (%s)\n"+
		"Address: %s\n"+
		"Total Collateral: %s\n"+
		"Total Debt: %s\n"+
		"Available to Borrow: %s\n"+
		"Liquidation Threshold: %s\n"+
		"LTV: %s\n"+
		"Health Factor: %s",
		n.ID, user.Hex(), usd(v[0]), usd(v[1]), usd(v[2]), bps(v[3]), bps(v[4]), healthFactor(v[5])), nil
}

type reserveInput struct {
	TokenAddress string `json:"token_address" description:"ERC20 token contract address of the reserve/market to query"`
	NetworkID    string `json:"network_id,omitempty" description:"Network of the market to query: ethereum-mainnet, polygon-mainnet, arbitrum-mainnet, optimism-mainnet, base-mainnet or bnb-mainnet"`
}

var getReserveData = lending.TextTool(tool.Spec{
	Name:  "aave_v3_get_reserve_data",
	Title: "Get Reserve Data",
	Description: "Get Aave V3 reserve/market data: supply APY, borrow APY, " +
		"total supplied, total borrowed, and reserve configuration. " +
		"Provide the token contract address.",
	Parallel: true,
}, "failed to get reserve data", func(ctx context.Context, in reserveInput) (string, error) {
	id := cmp.Or(strings.TrimSpace(in.NetworkID), defaultNetwork)
	dep, err := deploymentOf(id)
	if err != nil {
		return "", err
	}
	c, n, err := lending.NetworkClient(ctx, id)
	if err != nil {
		return "", err
	}
	return reserveData(ctx, c, n, dep, in.TokenAddress)
})

func reserveData(ctx context.Context, c wallets.Client, n *wallets.Network, dep deployment, tokenAddress string) (string, error) {
	token, err := wallets.ParseAddress(tokenAddress)
	if err != nil {
		return "", err
	}
	var (
		reserve, config []any
		info            lending.Token
	)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		reserve, err = wallets.Call(gctx, c, dep.dataProvider, dataProviderABI, "getReserveData", token)
		return err
	})
	g.Go(func() (err error) {
		config, err = wallets.Call(gctx, c, dep.dataProvider, dataProviderABI, "getReserveConfigurationData", token)
		return err
	})
	g.Go(func() (err error) {
		info, err = lending.TokenInfo(gctx, c, n.ChainID, token)
		return err
	})
	if err := g.Wait(); err != nil {
		return "", err
	}
	r := bigs(reserve[:8]) // totals and rates; later fields are unused
	decimals := uint8(min(config[0].(*big.Int).Uint64(), 255))
	cfg := bigs(config[1:5])
	collateral, borrowing, stable, active, frozen :=
		config[5].(bool), config[6].(bool), config[7].(bool), config[8].(bool), config[9].(bool)

	var status []string
	if !active {
		status = append(status, "Inactive")
	}
	if frozen {
		status = append(status, "Frozen")
	}
	if len(status) == 0 {
		status = append(status, "Active")
	}
	sym := info.Symbol
	return fmt.Sprintf("**Aave V3 Reserve Data — %s** (%s)\n"+
		"Status: %s\n"+
		"Supply APY: %s\n"+
		"Variable Borrow APY: %s\n"+
		"Stable Borrow APY: %s\n"+
		"Total Supplied: %s %s\n"+
		"Total Borrowed: %s %s\n"+
		"LTV: %s\n"+
		"Liquidation Threshold: %s\n"+
		"Liquidation Bonus: %s\n"+
		"Reserve Factor: %s\n"+
		"Collateral Enabled: %t\n"+
		"Borrowing Enabled: %t\n"+
		"Stable Borrow Enabled: %t",
		sym, n.ID, strings.Join(status, ", "),
		ray(r[5]), ray(r[6]), ray(r[7]),
		wallets.FormatUnits(r[2], decimals), sym,
		wallets.FormatUnits(new(big.Int).Add(r[3], r[4]), decimals), sym,
		bps(cfg[0]), bps(cfg[1]), bps(cfg[2]), bps(cfg[3]),
		collateral, borrowing, stable), nil
}

// bigs converts unpacked uint outputs.
func bigs(out []any) []*big.Int {
	v := make([]*big.Int, len(out))
	for i, o := range out {
		v[i] = o.(*big.Int)
	}
	return v
}
