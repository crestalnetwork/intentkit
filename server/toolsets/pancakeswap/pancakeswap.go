// Package pancakeswap swaps tokens and manages full-range V3 liquidity
// positions on PancakeSwap with the team's wallets, staking new positions
// in the MasterChef V3 farm for CAKE rewards.
package pancakeswap

import (
	"cmp"
	"context"
	_ "embed"

	"github.com/ethereum/go-ethereum/common"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/dex"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed pancakeswap.png
var icon []byte

func init() {
	tool.Register(&tool.Toolset{
		Name:        "pancakeswap",
		Title:       "PancakeSwap",
		Description: "Swap tokens and manage V3 liquidity positions on PancakeSwap DEX",
		Tags:        []string{"DeFi"},
		Wallet:      true,
		Icon:        "pancakeswap.png",
		IconData:    icon,
		Tools:       []*tool.Tool{quote, swap, getPositions, addLiquidity, removeLiquidity},
	})
}

// PancakeSwap V3 deploys QuoterV2, the position manager and the factory at
// the same address on every chain.
var (
	quoterV2  = common.HexToAddress("0xB048Bbc1Ee6b733FFfCFb9e9CeF7375518e25997")
	positions = common.HexToAddress("0x46A15B0b27311cedF172AB29E4f4766fbE7F4364")
	factory   = common.HexToAddress("0x0BFbCF9fa4f9C56B0F40a671Ad40E0805A091865")
)

func deployment(router, wrapped, symbol, masterChef string) *dex.Deployment {
	return &dex.Deployment{Quoter: quoterV2, Router: common.HexToAddress(router), PositionManager: positions, Factory: factory,
		Wrapped: common.HexToAddress(wrapped), WrappedSymbol: symbol, Farm: common.HexToAddress(masterChef)}
}

var protocol = &dex.Protocol{
	Name:   "PancakeSwap V3",
	Prefix: "pancakeswap",
	Kind:   dex.FeeTier,
	Pools:  []dex.Pool{{Key: 100, Spacing: 1}, {Key: 500, Spacing: 10}, {Key: 2500, Spacing: 50}, {Key: 10000, Spacing: 200}},
	Deployments: map[string]*dex.Deployment{
		"bnb-mainnet": deployment("0x13f4EA83D0bd40E75C8222255bc855a974568Dd4",
			"0xbb4CdB9CBd36B01bD1cBaEBF2De08d9173bc095c", "WBNB", "0x556B9306565093C855AEA9AE92A594704c2Cd59e"),
		"ethereum-mainnet": deployment("0x13f4EA83D0bd40E75C8222255bc855a974568Dd4",
			"0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2", "WETH", "0x556B9306565093C855AEA9AE92A594704c2Cd59e"),
		"base-mainnet": deployment("0x678Aa4bF4E210cf2166753e054d5b7c31cc7fa86",
			"0x4200000000000000000000000000000000000006", "WETH", "0xC6A2Db661D5a5690172d8eB0a7DEA2d3008665A3"),
		"arbitrum-mainnet": deployment("0x32226588378236Fd0c7c4053999F88aC0e5cAc77",
			"0x82aF49447D8a07e3bd95BD0d56f35241523fBab1", "WETH", "0x5e09ACf80C0296740eC5d6F643005a4ef8DaA694"),
		// Linea is not a wallet network; only quotes can name it.
		"linea-mainnet": deployment("0x678Aa4bF4E210cf2166753e054d5b7c31cc7fa86",
			"0xe5D7C2a44FfDDf6b295A15c148167daaAf5Cf34f", "WETH", "0x22E2f236065B780FA33EC8C4E58b99ebc8B55c57"),
	},
	Unsupported: dex.NotSupported("PancakeSwap",
		"bnb-mainnet", "ethereum-mainnet", "base-mainnet", "arbitrum-mainnet", "linea-mainnet"),
	Farm: masterChef{},
	// The Python add_liquidity tool kept staked position lists under its own
	// name (its other tools never found them), so existing lists live there.
	StakedTool: "pancakeswap_add_liquidity",
}

// defaultNetwork is where quotes run when no network is named.
const defaultNetwork = "base-mainnet"

type quoteInput struct {
	TokenIn   string `json:"token_in" description:"Input token address, or 'native' for native token"`
	TokenOut  string `json:"token_out" description:"Output token address, or 'native' for native token"`
	Amount    string `json:"amount" description:"Amount to swap in human-readable format (e.g. '1.5')"`
	NetworkID string `json:"network_id,omitempty" description:"Network to quote on: bnb-mainnet, ethereum-mainnet, base-mainnet, arbitrum-mainnet or linea-mainnet"`
}

var quote = tool.New(tool.Spec{
	Name:  "pancakeswap_quote",
	Title: "Swap Quote",
	Description: "Get a PancakeSwap V3 swap quote. Returns expected output amount. " +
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
	Name:  "pancakeswap_swap",
	Title: "Execute Swap",
	Description: "Execute a token swap on PancakeSwap V3. " +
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
	Name:  "pancakeswap_get_positions",
	Title: "View Positions",
	Description: "View PancakeSwap V3 liquidity positions including pool details, " +
		"liquidity amounts, uncollected fees, and farming status.",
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
	FeeTier       *int64   `json:"fee_tier,omitempty" description:"Fee tier: 100 (0.01%), 500 (0.05%), 2500 (0.25%), 10000 (1%)"`
	Slippage      *float64 `json:"slippage,omitempty" description:"Slippage tolerance in percent (e.g. 0.5 for 0.5%)"`
}

var addLiquidity = tool.New(tool.Spec{
	Name:  "pancakeswap_add_liquidity",
	Title: "Add Liquidity",
	Description: "Add liquidity to a PancakeSwap V3 pool. Creates a full-range position. " +
		"Auto-stakes into MasterChef V3 farm if eligible for CAKE rewards. " +
		"Provide token addresses and amounts in human-readable format.",
	TeamOnly: true,
}, func(ctx context.Context, in addInput) (tool.Result, error) {
	return dex.WithWallet(ctx, in.WalletAddress, func(w wallets.Wallet, st dex.Store) (string, error) {
		return protocol.AddLiquidity(ctx, w, st, dex.AddRequest{TokenA: in.TokenA, TokenB: in.TokenB,
			AmountA: in.AmountA, AmountB: in.AmountB, Key: dex.Or(in.FeeTier, 2500), Slippage: dex.Or(in.Slippage, 0.5)})
	})
})

type removeInput struct {
	WalletAddress string   `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
	TokenID       int64    `json:"token_id" description:"NFT position ID to remove liquidity from"`
	Percentage    *float64 `json:"percentage,omitempty" description:"Percentage of liquidity to remove (1-100)"`
	Slippage      *float64 `json:"slippage,omitempty" description:"Slippage tolerance in percent (e.g. 0.5 for 0.5%)"`
}

var removeLiquidity = tool.New(tool.Spec{
	Name:  "pancakeswap_remove_liquidity",
	Title: "Remove Liquidity",
	Description: "Remove liquidity from a PancakeSwap V3 position. " +
		"Auto-unstakes from MasterChef V3 farm if staked. " +
		"Specify percentage (1-100) to partially or fully remove.",
	TeamOnly: true,
}, func(ctx context.Context, in removeInput) (tool.Result, error) {
	return dex.WithWallet(ctx, in.WalletAddress, func(w wallets.Wallet, st dex.Store) (string, error) {
		slippage := dex.Or(in.Slippage, 0.5)
		return protocol.RemoveLiquidity(ctx, w, st, dex.RemoveRequest{TokenID: in.TokenID,
			Percentage: dex.Or(in.Percentage, 100), Slippage: &slippage})
	})
})
