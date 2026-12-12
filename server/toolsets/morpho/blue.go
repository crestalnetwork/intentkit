package morpho

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/shopspring/decimal"
	"golang.org/x/sync/errgroup"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/lending"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/onchain"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

// market is a Morpho Blue market an action moves one of its tokens in.
type market struct {
	id     [32]byte
	params marketParams
	token  common.Address // the collateral or the loan token
	info   lending.Token
}

// openMarket resolves the market an action names on the wallet's network,
// with its collateral token (collateral) or loan token.
func openMarket(ctx context.Context, w wallets.Wallet, marketID string, collateral bool) (market, error) {
	if err := checkNetwork(w.Network().ID); err != nil {
		return market{}, err
	}
	id, err := parseMarketID(marketID)
	if err != nil {
		return market{}, err
	}
	out, err := wallets.Call(ctx, w.Client(), morphoBlue, blueABI, "idToMarketParams", id)
	if err != nil {
		return market{}, err
	}
	p, err := unpackMarketParams(out, marketID)
	if err != nil {
		return market{}, err
	}
	token := p.LoanToken
	if collateral {
		token = p.CollateralToken
	}
	info, err := lending.TokenInfo(ctx, w.Client(), w.Network().ChainID, token)
	return market{id: id, params: p, token: token, info: info}, err
}

type supplyCollateralInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	MarketID      string `json:"market_id" description:"Morpho Blue market ID (bytes32 hex string)"`
	Amount        string `json:"amount" description:"Amount of collateral in whole units (e.g. '1' for 1 WETH)"`
}

func (in supplyCollateralInput) Wallet() string { return in.WalletAddress }

var supplyCollateral = lending.SigningTool(tool.Spec{
	Name:  "morpho_supply_collateral",
	Title: "Supply Collateral",
	Description: "Supply collateral to a Morpho Blue market. " +
		"Provide market_id (bytes32) and amount in whole units. " +
		"The collateral token is determined by the market.",
}, "supply collateral failed", doSupplyCollateral)

func doSupplyCollateral(ctx context.Context, w wallets.Wallet, in supplyCollateralInput) (string, error) {
	m, err := openMarket(ctx, w, in.MarketID, true)
	if err != nil {
		return "", err
	}
	amount, err := onchain.ParseAmount(in.Amount, m.info.Decimals)
	if err != nil {
		return "", err
	}
	if err := lending.EnsureAllowance(ctx, w, m.token, morphoBlue, amount); err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, morphoBlue, blueABI, "supplyCollateral", m.params, amount, w.Address(), []byte{})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Morpho Blue Supply Collateral**\nSupplied: %s %s\nMarket: %s\nTx: %s",
		in.Amount, m.info.Symbol, in.MarketID, h.Hex()), nil
}

type withdrawCollateralInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	MarketID      string `json:"market_id" description:"Morpho Blue market ID (bytes32 hex string)"`
	Amount        string `json:"amount" description:"Amount of collateral to withdraw in whole units (e.g. '1' for 1 WETH)"`
}

func (in withdrawCollateralInput) Wallet() string { return in.WalletAddress }

var withdrawCollateral = lending.SigningTool(tool.Spec{
	Name:  "morpho_withdraw_collateral",
	Title: "Withdraw Collateral",
	Description: "Withdraw collateral from a Morpho Blue market. " +
		"Provide market_id (bytes32) and amount in whole units. " +
		"Ensure sufficient collateral and no liquidation risk.",
}, "withdraw collateral failed", doWithdrawCollateral)

func doWithdrawCollateral(ctx context.Context, w wallets.Wallet, in withdrawCollateralInput) (string, error) {
	m, err := openMarket(ctx, w, in.MarketID, true)
	if err != nil {
		return "", err
	}
	amount, err := onchain.ParseAmount(in.Amount, m.info.Decimals)
	if err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, morphoBlue, blueABI, "withdrawCollateral", m.params, amount, w.Address(), w.Address())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Morpho Blue Withdraw Collateral**\nWithdrawn: %s %s\nMarket: %s\nTx: %s",
		in.Amount, m.info.Symbol, in.MarketID, h.Hex()), nil
}

type borrowInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	MarketID      string `json:"market_id" description:"Morpho Blue market ID (bytes32 hex string)"`
	Amount        string `json:"amount" description:"Amount to borrow in whole units (e.g. '1000' for 1000 USDC)"`
}

func (in borrowInput) Wallet() string { return in.WalletAddress }

var borrow = lending.SigningTool(tool.Spec{
	Name:  "morpho_borrow",
	Title: "Borrow",
	Description: "Borrow assets from a Morpho Blue market against your collateral. " +
		"You must have sufficient collateral supplied to the market. " +
		"Provide market_id (bytes32) and amount in whole units.",
}, "borrow failed", doBorrow)

func doBorrow(ctx context.Context, w wallets.Wallet, in borrowInput) (string, error) {
	m, err := openMarket(ctx, w, in.MarketID, false)
	if err != nil {
		return "", err
	}
	amount, err := onchain.ParseAmount(in.Amount, m.info.Decimals)
	if err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, morphoBlue, blueABI, "borrow", m.params, amount, new(big.Int), w.Address(), w.Address())
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Morpho Blue Borrow**\nBorrowed: %s %s\nMarket: %s\nTx: %s",
		in.Amount, m.info.Symbol, in.MarketID, h.Hex()), nil
}

type repayInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	MarketID      string `json:"market_id" description:"Morpho Blue market ID (bytes32 hex string)"`
	Amount        string `json:"amount" description:"Amount to repay in whole units (e.g. '100'), or 'max' to repay full debt"`
}

func (in repayInput) Wallet() string { return in.WalletAddress }

var repay = lending.SigningTool(tool.Spec{
	Name:  "morpho_repay",
	Title: "Repay",
	Description: "Repay borrowed assets in a Morpho Blue market. " +
		"Use 'max' as amount to repay the full outstanding debt. " +
		"Provide market_id (bytes32) and amount in whole units.",
}, "repay failed", doRepay)

func doRepay(ctx context.Context, w wallets.Wallet, in repayInput) (string, error) {
	m, err := openMarket(ctx, w, in.MarketID, false)
	if err != nil {
		return "", err
	}
	assets, shares, approval := new(big.Int), new(big.Int), (*big.Int)(nil)
	shown := in.Amount
	if lending.IsMax(in.Amount) {
		// Repay by shares so the whole debt, interest included, is cleared.
		pos, err := wallets.Call(ctx, w.Client(), morphoBlue, blueABI, "position", m.id, w.Address())
		if err != nil {
			return "", err
		}
		if shares = pos[1].(*big.Int); shares.Sign() == 0 {
			return "No debt to repay in this market.", nil
		}
		// The debt must be covered by the balance, so approving the balance
		// suffices (no unlimited approval).
		if approval, err = wallets.ERC20Balance(ctx, w.Client(), m.token, w.Address()); err != nil {
			return "", err
		}
		shown = "max"
	} else {
		if assets, err = onchain.ParseAmount(in.Amount, m.info.Decimals); err != nil {
			return "", err
		}
		approval = assets
	}
	if err := lending.EnsureAllowance(ctx, w, m.token, morphoBlue, approval); err != nil {
		return "", err
	}
	h, err := lending.Exec(ctx, w, morphoBlue, blueABI, "repay", m.params, assets, shares, w.Address(), []byte{})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("**Morpho Blue Repay**\nRepaid: %s %s\nMarket: %s\nTx: %s",
		shown, m.info.Symbol, in.MarketID, h.Hex()), nil
}

type positionInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	MarketID      string `json:"market_id" description:"Morpho Blue market ID (bytes32 hex string)"`
	UserAddress   string `json:"user_address,omitempty" description:"Optional address to query instead of wallet_address."`
}

func (in positionInput) Wallet() string { return in.WalletAddress }

var getPosition = lending.ReadTool(tool.Spec{
	Name:  "morpho_get_position",
	Title: "Get Position",
	Description: "Get user position in a Morpho Blue market: supply shares, borrow shares, " +
		"collateral amount, and market totals. Provide the market ID (bytes32).",
}, "failed to get position", position)

func position(ctx context.Context, c wallets.Client, n *wallets.Network, in positionInput) (string, error) {
	if err := checkNetwork(n.ID); err != nil {
		return "", err
	}
	user, err := wallets.ParseAddress(cmp.Or(strings.TrimSpace(in.UserAddress), in.WalletAddress))
	if err != nil {
		return "", err
	}
	id, err := parseMarketID(in.MarketID)
	if err != nil {
		return "", err
	}
	var pos, mkt, params []any
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		pos, err = wallets.Call(gctx, c, morphoBlue, blueABI, "position", id, user)
		return err
	})
	g.Go(func() (err error) {
		mkt, err = wallets.Call(gctx, c, morphoBlue, blueABI, "market", id)
		return err
	})
	g.Go(func() (err error) {
		params, err = wallets.Call(gctx, c, morphoBlue, blueABI, "idToMarketParams", id)
		return err
	})
	if err := g.Wait(); err != nil {
		return "", err
	}
	p, err := unpackMarketParams(params, in.MarketID)
	if err != nil {
		return "", err
	}
	var loan, coll lending.Token
	g, gctx = errgroup.WithContext(ctx)
	g.Go(func() (err error) {
		loan, err = lending.TokenInfo(gctx, c, n.ChainID, p.LoanToken)
		return err
	})
	g.Go(func() (err error) {
		coll, err = lending.TokenInfo(gctx, c, n.ChainID, p.CollateralToken)
		return err
	})
	if err := g.Wait(); err != nil {
		return "", err
	}
	supplyShares, borrowShares, collateral := pos[0].(*big.Int), pos[1].(*big.Int), pos[2].(*big.Int)
	totalSupplyAssets, totalSupplyShares := mkt[0].(*big.Int), mkt[1].(*big.Int)
	totalBorrowAssets, totalBorrowShares := mkt[2].(*big.Int), mkt[3].(*big.Int)
	return fmt.Sprintf("**Morpho Blue Position**\n"+
		"Market: %s\n"+
		"User: %s\n"+
		"Supply: %s %s\n"+
		"Borrow: %s %s\n"+
		"Collateral: %s %s\n"+
		"LLTV: %s%%\n"+
		"Network: %s",
		in.MarketID, user.Hex(),
		wallets.FormatUnits(sharesToAssets(supplyShares, totalSupplyAssets, totalSupplyShares), loan.Decimals), loan.Symbol,
		wallets.FormatUnits(sharesToAssets(borrowShares, totalBorrowAssets, totalBorrowShares), loan.Decimals), loan.Symbol,
		wallets.FormatUnits(collateral, coll.Decimals), coll.Symbol,
		decimal.NewFromBigInt(p.Lltv, -16).StringFixedBank(2), n.ID), nil
}

// sharesToAssets converts market shares to assets, rounding down.
func sharesToAssets(shares, totalAssets, totalShares *big.Int) *big.Int {
	if totalShares.Sign() == 0 {
		return new(big.Int)
	}
	v := new(big.Int).Mul(shares, totalAssets)
	return v.Quo(v, totalShares)
}
