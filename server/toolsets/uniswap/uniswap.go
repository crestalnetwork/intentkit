// Package uniswap swaps tokens and manages full-range V3 liquidity
// positions on Uniswap with the team's wallets.
package uniswap

import (
	"cmp"
	"context"
	_ "embed"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed uniswap.svg
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "uniswap",
		Title:       "Uniswap",
		Description: "Swap tokens and manage V3 liquidity positions on Uniswap DEX",
		Tags:        []string{"DeFi"},
		Wallet:      true,
		Icon:        "uniswap.svg",
		IconData:    icon,
		Tools:       []*tool.Tool{quote, swap, getPositions, addLiquidity, removeLiquidity},
	})
}

// Uniswap V3 periphery: QuoterV2, SwapRouter02, NonfungiblePositionManager
// and the factory share addresses everywhere but Base.
var (
	quoterV2   = common.HexToAddress("0x61fFE014bA17989E743c5F6cB21bF9697530B21e")
	swapRouter = common.HexToAddress("0x68b3465833fb72A70ecDF485E0e4C7bD8665Fc45")
	positions  = common.HexToAddress("0xC36442b4a4522E871399CD717aBDD847Ab11FE88")
	factory    = common.HexToAddress("0x1F98431c8aD98523631AE4a59f267346ea31F984")
)

func deployment(wrapped, symbol string) *dex.Deployment {
	return &dex.Deployment{Quoter: quoterV2, Router: swapRouter, PositionManager: positions, Factory: factory,
		Wrapped: common.HexToAddress(wrapped), WrappedSymbol: symbol}
}

var protocol = &dex.Protocol{
	Name:   "Uniswap V3",
	Prefix: "uniswap",
	Kind:   dex.FeeTier,
	Pools:  []dex.Pool{{Key: 100, Spacing: 1}, {Key: 500, Spacing: 10}, {Key: 3000, Spacing: 60}, {Key: 10000, Spacing: 200}},
	Deployments: map[string]*dex.Deployment{
		"ethereum-mainnet": deployment("0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2", "WETH"),
		"arbitrum-mainnet": deployment("0x82aF49447D8a07e3bd95BD0d56f35241523fBab1", "WETH"),
		"optimism-mainnet": deployment("0x4200000000000000000000000000000000000006", "WETH"),
		"polygon-mainnet":  deployment("0x0d500B1d8E8eF31E21C99d1Db9A6444d3ADf1270", "WMATIC"),
		"base-mainnet": {
			Quoter:          common.HexToAddress("0x3d4e44Eb1374240CE5F1B871ab261CD16335B76a"),
			Router:          common.HexToAddress("0x2626664c2603336E57B271c5C0b26F421741e481"),
			PositionManager: common.HexToAddress("0x03a520b32C04BF3bEEf7BEb72E919cf822Ed34f1"),
			Factory:         common.HexToAddress("0x33128a8fC17869897dcE68Ed026d694621f6FDfD"),
			Wrapped:         common.HexToAddress("0x4200000000000000000000000000000000000006"),
			WrappedSymbol:   "WETH",
		},
	},
	Unsupported: dex.NotSupported("Uniswap",
		"ethereum-mainnet", "arbitrum-mainnet", "optimism-mainnet", "polygon-mainnet", "base-mainnet"),
}

// defaultNetwork is where quotes run when no network is named.
const defaultNetwork = "base-mainnet"

type quoteInput struct {
	TokenIn   string `json:"token_in" description:"Input token address, or 'native' for native token"`
	TokenOut  string `json:"token_out" description:"Output token address, or 'native' for native token"`
	Amount    string `json:"amount" description:"Amount to swap in human-readable format (e.g. '1.5')"`
	NetworkID string `json:"network_id,omitempty" description:"Network to quote on: ethereum-mainnet, arbitrum-mainnet, optimism-mainnet, polygon-mainnet or base-mainnet"`
}

var quote = tool.New(tool.Spec{
	Name:  "uniswap_quote",
	Title: "Swap Quote",
	Description: "Get a Uniswap V3 swap quote. Returns expected output amount. " +
		"Provide token contract addresses and amount in human-readable format.",
	Parallel: true,
}, func(ctx context.Context, in quoteInput) (tool.Result, error) {
	return protocol.QuoteOn(ctx, cmp.Or(in.NetworkID, defaultNetwork),
		dex.QuoteRequest{TokenIn: in.TokenIn, TokenOut: in.TokenOut, Amount: in.Amount})
})

type swapInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenIn       string   `json:"token_in" description:"Input token address, or 'native' for native token"`
	TokenOut      string   `json:"token_out" description:"Output token address, or 'native' for native token"`
	Amount        string   `json:"amount" description:"Amount to swap in human-readable format (e.g. '1.5')"`
	Slippage      *float64 `json:"slippage,omitempty" description:"Slippage tolerance in percent (e.g. 0.5 for 0.5%)"`
}

var swap = tool.New(tool.Spec{
	Name:  "uniswap_swap",
	Title: "Execute Swap",
	Description: "Execute a token swap on Uniswap V3. " +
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
	Name:  "uniswap_get_positions",
	Title: "View Positions",
	Description: "View Uniswap V3 liquidity positions including pool details, " +
		"liquidity amounts, and uncollected fees.",
	Parallel: true,
}, func(ctx context.Context, in positionsInput) (tool.Result, error) {
	return protocol.PositionsOf(ctx, in.WalletAddress)
})

type addInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenA        string   `json:"token_a" description:"First token address, or 'native' for native token"`
	TokenB        string   `json:"token_b" description:"Second token address, or 'native' for native token"`
	AmountA       string   `json:"amount_a" description:"Amount of first token in human-readable format (e.g. '1.5')"`
	AmountB       string   `json:"amount_b" description:"Amount of second token in human-readable format (e.g. '1.5')"`
	FeeTier       *int64   `json:"fee_tier,omitempty" description:"Fee tier: 100 (0.01%), 500 (0.05%), 3000 (0.3%), 10000 (1%)"`
	Slippage      *float64 `json:"slippage,omitempty" description:"Slippage tolerance in percent (e.g. 0.5 for 0.5%)"`
}

var addLiquidity = tool.New(tool.Spec{
	Name:  "uniswap_add_liquidity",
	Title: "Add Liquidity",
	Description: "Add liquidity to a Uniswap V3 pool. Creates a full-range position. " +
		"Provide token addresses and amounts in human-readable format.",
	TeamOnly: true,
}, func(ctx context.Context, in addInput) (tool.Result, error) {
	return dex.WithWallet(ctx, in.WalletAddress, func(w wallets.Wallet, st dex.Store) (string, error) {
		return protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: in.TokenA, TokenB: in.TokenB,
			AmountA: in.AmountA, AmountB: in.AmountB, Key: dex.Or(in.FeeTier, 3000), Slippage: dex.Or(in.Slippage, 0.5)})
	})
})

type removeInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenID       int64    `json:"token_id" description:"NFT position ID to remove liquidity from"`
	Percentage    *float64 `json:"percentage,omitempty" description:"Percentage of liquidity to remove (1-100)"`
}

var removeLiquidity = tool.New(tool.Spec{
	Name:  "uniswap_remove_liquidity",
	Title: "Remove Liquidity",
	Description: "Remove liquidity from a Uniswap V3 position. " +
		"Specify percentage (1-100) to partially or fully remove.",
	TeamOnly: true,
}, func(ctx context.Context, in removeInput) (tool.Result, error) {
	return dex.WithWallet(ctx, in.WalletAddress, func(w wallets.Wallet, st dex.Store) (string, error) {
		return protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: in.TokenID, Percentage: dex.Or(in.Percentage, 100)})
	})
})
