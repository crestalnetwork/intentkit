// Package aerodrome swaps tokens and manages full-range Slipstream
// (concentrated liquidity) positions on Aerodrome, Base's main DEX, with
// the team's wallets, staking new positions in their pool's gauge for AERO
// rewards.
package aerodrome

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed aerodrome.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "aerodrome",
		Title:       "Aerodrome",
		Description: "Swap tokens and manage Slipstream CL liquidity positions on Aerodrome DEX (Base)",
		Tags:        []string{"DeFi"},
		Wallet:      true,
		Icon:        "aerodrome.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{quote, swap, getPositions, addLiquidity, removeLiquidity},
	})
}

// baseNetwork is the only network Aerodrome runs on; quotes always use it.
// A variable so tests can point quotes at a simulated chain.
var baseNetwork = "base-mainnet"

var protocol = &dex.Protocol{
	Name:   "Aerodrome Slipstream",
	Prefix: "aerodrome",
	Kind:   dex.TickSpacing,
	// 1 (stable), 50 (medium), 100 (standard), 200 (volatile).
	Pools: dex.TickSpacings(1, 50, 100, 200),
	Deployments: map[string]*dex.Deployment{
		"base-mainnet": {
			Quoter:          common.HexToAddress("0x254cF9E1E6e233aa1AC962CB9B05b2cfeAaE15b0"),
			Router:          common.HexToAddress("0xBE6D8f0d05cC4be24d5167a3eF062215bE6D18a5"),
			PositionManager: common.HexToAddress("0x827922686190790b37229fd06084350E74485b72"),
			Factory:         common.HexToAddress("0x5e7BB104d84c7CB9B682AaC2F3d509f5F406809A"),
			Wrapped:         common.HexToAddress("0x4200000000000000000000000000000000000006"),
			WrappedSymbol:   "WETH",
			// The Voter maps pools to their gauges.
			Farm: common.HexToAddress("0x16613524e02ad97eDfeF371bC883F2F5d6C480A5"),
		},
	},
	Unsupported: func(id string) error {
		return fmt.Errorf("Aerodrome is only supported on Base. Wallet network: %s", id) //nolint:staticcheck // ST1005: starts with a brand name
	},
	Farm:       gaugeFarm{},
	StakedTool: "aerodrome",
}

type quoteInput struct {
	TokenIn  string `json:"token_in" description:"Input token address, or 'native' for ETH on Base"`
	TokenOut string `json:"token_out" description:"Output token address, or 'native' for ETH on Base"`
	Amount   string `json:"amount" description:"Amount to swap in human-readable format (e.g. '1.5')"`
}

var quote = tool.New(tool.Spec{
	Name:  "aerodrome_quote",
	Title: "Swap Quote",
	Description: "Get an Aerodrome Slipstream swap quote on Base. Returns expected output amount. " +
		"Provide token contract addresses and amount in human-readable format.",
	Parallel: true,
}, func(ctx context.Context, in quoteInput) (tool.Result, error) {
	return protocol.QuoteOn(ctx, baseNetwork, dex.QuoteRequest{TokenIn: in.TokenIn, TokenOut: in.TokenOut, Amount: in.Amount})
})

type swapInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenIn       string   `json:"token_in" description:"Input token address, or 'native' for ETH on Base"`
	TokenOut      string   `json:"token_out" description:"Output token address, or 'native' for ETH on Base"`
	Amount        string   `json:"amount" description:"Amount to swap in human-readable format (e.g. '1.5')"`
	Slippage      *float64 `json:"slippage,omitempty" description:"Slippage tolerance in percent (e.g. 0.5 for 0.5%)"`
}

var swap = tool.New(tool.Spec{
	Name:  "aerodrome_swap",
	Title: "Execute Swap",
	Description: "Execute a token swap on Aerodrome Slipstream (Base). " +
		"Handles ERC20 approval automatically. " +
		"Provide token contract addresses and amount in human-readable format.",
	TeamOnly: true,
}, func(ctx context.Context, in swapInput) (tool.Result, error) {
	return dex.WithWallet(ctx, in.WalletAddress, func(w wallets.Wallet, _ dex.Store) (string, error) {
		return protocol.Swap(ctx, w, dex.SwapRequest{TokenIn: in.TokenIn, TokenOut: in.TokenOut, Amount: in.Amount,
			Slippage: dex.Or(in.Slippage, 0.5)})
	})
})

type positionsInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
}

var getPositions = tool.New(tool.Spec{
	Name:  "aerodrome_get_positions",
	Title: "View Positions",
	Description: "View Aerodrome Slipstream liquidity positions on Base including " +
		"pool details, liquidity amounts, uncollected fees, and farming status.",
	Parallel: true,
}, func(ctx context.Context, in positionsInput) (tool.Result, error) {
	return protocol.PositionsOf(ctx, in.WalletAddress)
})

type addInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenA        string   `json:"token_a" description:"First token address, or 'native' for ETH on Base"`
	TokenB        string   `json:"token_b" description:"Second token address, or 'native' for ETH on Base"`
	AmountA       string   `json:"amount_a" description:"Amount of first token in human-readable format (e.g. '1.5')"`
	AmountB       string   `json:"amount_b" description:"Amount of second token in human-readable format (e.g. '1.5')"`
	TickSpacing   *int64   `json:"tick_spacing,omitempty" description:"Tick spacing: 1 (stable), 50 (medium), 100 (standard), 200 (volatile)"`
	Slippage      *float64 `json:"slippage,omitempty" description:"Slippage tolerance in percent (e.g. 0.5 for 0.5%)"`
}

var addLiquidity = tool.New(tool.Spec{
	Name:  "aerodrome_add_liquidity",
	Title: "Add Liquidity",
	Description: "Add liquidity to an Aerodrome Slipstream pool on Base. " +
		"Creates a full-range CL position. " +
		"Auto-stakes into gauge for AERO rewards if eligible. " +
		"Provide token addresses and amounts in human-readable format.",
	TeamOnly: true,
}, func(ctx context.Context, in addInput) (tool.Result, error) {
	return dex.WithWallet(ctx, in.WalletAddress, func(w wallets.Wallet, st dex.Store) (string, error) {
		return protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: in.TokenA, TokenB: in.TokenB,
			AmountA: in.AmountA, AmountB: in.AmountB, Key: dex.Or(in.TickSpacing, 100), Slippage: dex.Or(in.Slippage, 0.5)})
	})
})

type removeInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenID       int64    `json:"token_id" description:"NFT position ID to remove liquidity from"`
	Percentage    *float64 `json:"percentage,omitempty" description:"Percentage of liquidity to remove (1-100)"`
	Slippage      *float64 `json:"slippage,omitempty" description:"Slippage tolerance in percent (e.g. 0.5 for 0.5%)"`
}

var removeLiquidity = tool.New(tool.Spec{
	Name:  "aerodrome_remove_liquidity",
	Title: "Remove Liquidity",
	Description: "Remove liquidity from an Aerodrome Slipstream position. " +
		"Auto-unstakes from gauge if staked, harvesting AERO rewards. " +
		"Specify percentage (1-100) to partially or fully remove.",
	TeamOnly: true,
}, func(ctx context.Context, in removeInput) (tool.Result, error) {
	return dex.WithWallet(ctx, in.WalletAddress, func(w wallets.Wallet, st dex.Store) (string, error) {
		slippage := dex.Or(in.Slippage, 0.5)
		return protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: in.TokenID,
			Percentage: dex.Or(in.Percentage, 100), Slippage: &slippage})
	})
})
