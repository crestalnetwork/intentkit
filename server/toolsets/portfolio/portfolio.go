// Package portfolio analyzes EVM wallets (balances, history, approvals,
// swaps, net worth, profitability, DeFi positions, NFTs) with the Moralis
// API. Responses are passed through to the model as JSON.
package portfolio

import (
	"cmp"
	"context"
	_ "embed"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/moralisapi"
)

//go:embed moralis.png
var icon []byte

// Defaults for portfolio requests.
const (
	defaultChain = "base"
	defaultLimit = 10
	defaultOrder = "DESC"
)

func init() {
	tool.Register(&tool.Toolset{
		Name:  "portfolio",
		Title: "Portfolio Analysis",
		Description: "Access blockchain wallet data and analytics through Moralis APIs for portfolio tracking, " +
			"token balances, and investment performance",
		Tags:      []string{"Analytics", "Crypto", "DeFi"},
		Web3:      true,
		Icon:      "moralis.png",
		IconData:  icon,
		Available: moralisapi.Available,
		Tools: []*tool.Tool{
			walletHistory, tokenBalances, walletApprovals, walletSwaps, walletNetWorth,
			walletProfitabilitySummary, walletProfitability, walletStats, walletDefiPositions, walletNFTs,
		},
	})
}

type historyInput struct {
	Address                     string `json:"address" description:"Wallet address."`
	Chain                       string `json:"chain,omitempty" description:"Chain to query."`
	Limit                       int    `json:"limit,omitempty" description:"Results per page."`
	Cursor                      string `json:"cursor,omitempty" description:"Pagination cursor."`
	FromBlock                   int64  `json:"from_block,omitempty" description:"Min block number."`
	ToBlock                     int64  `json:"to_block,omitempty" description:"Max block number."`
	FromDate                    string `json:"from_date,omitempty" description:"Start date filter."`
	ToDate                      string `json:"to_date,omitempty" description:"End date filter."`
	IncludeInternalTransactions *bool  `json:"include_internal_transactions,omitempty" description:"Include internal transactions."`
	NFTMetadata                 *bool  `json:"nft_metadata,omitempty" description:"Include NFT metadata."`
	Order                       string `json:"order,omitempty" description:"Sort order: ASC or DESC."`
}

var walletHistory = tool.New(tool.Spec{
	Name:        "portfolio_wallet_history",
	Title:       "Wallet Transaction History",
	Description: "Get transaction history for a wallet address.",
	Parallel:    true,
}, func(ctx context.Context, in historyInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("limit", cmp.Or(in.Limit, defaultLimit)).
		Set("order", cmp.Or(in.Order, defaultOrder)).
		Opt("cursor", in.Cursor).
		Opt("from_block", in.FromBlock).
		Opt("to_block", in.ToBlock).
		Opt("from_date", in.FromDate).
		Opt("to_date", in.ToDate).
		Opt("include_internal_transactions", in.IncludeInternalTransactions).
		Opt("nft_metadata", in.NFTMetadata)
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "history"), q)
})

type balancesInput struct {
	Address                    string   `json:"address" description:"Wallet address."`
	Chain                      string   `json:"chain,omitempty" description:"Chain to query."`
	ToBlock                    int64    `json:"to_block,omitempty" description:"Max block number for balances."`
	TokenAddresses             []string `json:"token_addresses,omitempty" description:"Filter by token addresses."`
	ExcludeSpam                *bool    `json:"exclude_spam,omitempty" description:"Exclude spam tokens."`
	ExcludeUnverifiedContracts *bool    `json:"exclude_unverified_contracts,omitempty" description:"Exclude unverified contracts."`
	Cursor                     string   `json:"cursor,omitempty" description:"Pagination cursor."`
	Limit                      int      `json:"limit,omitempty" description:"Results per page."`
	ExcludeNative              *bool    `json:"exclude_native,omitempty" description:"Exclude native balance."`
	MaxTokenInactivity         int      `json:"max_token_inactivity,omitempty" description:"Exclude tokens inactive for more than N days."`
	MinPairSideLiquidityUSD    float64  `json:"min_pair_side_liquidity_usd,omitempty" description:"Min liquidity in USD to include token."`
}

var tokenBalances = tool.New(tool.Spec{
	Name:        "portfolio_token_balances",
	Title:       "Token Balances",
	Description: "Get token balances and prices in USD for a wallet address.",
	Parallel:    true,
}, func(ctx context.Context, in balancesInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("limit", cmp.Or(in.Limit, defaultLimit)).
		Set("exclude_spam", moralisapi.Or(in.ExcludeSpam, true)).
		Set("exclude_unverified_contracts", moralisapi.Or(in.ExcludeUnverifiedContracts, true)).
		Opt("to_block", in.ToBlock).
		Opt("token_addresses", in.TokenAddresses).
		Opt("cursor", in.Cursor).
		Opt("exclude_native", in.ExcludeNative).
		Opt("max_token_inactivity", in.MaxTokenInactivity).
		Opt("min_pair_side_liquidity_usd", in.MinPairSideLiquidityUSD)
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "tokens"), q)
})

type approvalsInput struct {
	Address string `json:"address" description:"Wallet address."`
	Chain   string `json:"chain,omitempty" description:"Chain to query."`
	Cursor  string `json:"cursor,omitempty" description:"Pagination cursor."`
	Limit   int    `json:"limit,omitempty" description:"Results per page."`
}

var walletApprovals = tool.New(tool.Spec{
	Name:        "portfolio_wallet_approvals",
	Title:       "Wallet Approvals",
	Description: "Get active ERC20 token approvals for a wallet.",
	Parallel:    true,
}, func(ctx context.Context, in approvalsInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("limit", cmp.Or(in.Limit, defaultLimit)).
		Opt("cursor", in.Cursor)
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "approvals"), q)
})

type swapsInput struct {
	Address          string   `json:"address" description:"Wallet address."`
	Chain            string   `json:"chain,omitempty" description:"Chain to query."`
	Cursor           string   `json:"cursor,omitempty" description:"Pagination cursor."`
	Limit            int      `json:"limit,omitempty" description:"Results per page."`
	FromBlock        string   `json:"from_block,omitempty" description:"Min block number."`
	ToBlock          string   `json:"to_block,omitempty" description:"Max block number."`
	FromDate         string   `json:"from_date,omitempty" description:"Start date filter."`
	ToDate           string   `json:"to_date,omitempty" description:"End date filter."`
	Order            string   `json:"order,omitempty" description:"Sort order: ASC or DESC."`
	TransactionTypes []string `json:"transaction_types,omitempty" description:"Filter by type: buy, sell."`
}

var walletSwaps = tool.New(tool.Spec{
	Name:        "portfolio_wallet_swaps",
	Title:       "Wallet Swaps",
	Description: "Get swap transactions (buy/sell) for a wallet.",
	Parallel:    true,
}, func(ctx context.Context, in swapsInput) (tool.Result, error) {
	// This endpoint takes camelCase filter names.
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("limit", cmp.Or(in.Limit, defaultLimit)).
		Set("order", cmp.Or(in.Order, defaultOrder)).
		Opt("cursor", in.Cursor).
		Opt("fromBlock", in.FromBlock).
		Opt("toBlock", in.ToBlock).
		Opt("fromDate", in.FromDate).
		Opt("toDate", in.ToDate).
		Opt("transactionTypes", in.TransactionTypes)
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "swaps"), q)
})

type netWorthInput struct {
	Address                    string   `json:"address" description:"Wallet address."`
	Chains                     []string `json:"chains,omitempty" description:"Chains to query."`
	ExcludeSpam                *bool    `json:"exclude_spam,omitempty" description:"Exclude spam tokens."`
	ExcludeUnverifiedContracts *bool    `json:"exclude_unverified_contracts,omitempty" description:"Exclude unverified contracts."`
	MaxTokenInactivity         *int     `json:"max_token_inactivity,omitempty" description:"Exclude tokens inactive for more than N days."`
	MinPairSideLiquidityUSD    *float64 `json:"min_pair_side_liquidity_usd,omitempty" description:"Min liquidity in USD to include token."`
}

var walletNetWorth = tool.New(tool.Spec{
	Name:        "portfolio_wallet_net_worth",
	Title:       "Wallet Net Worth",
	Description: "Get wallet net worth in USD across multiple chains.",
	Parallel:    true,
}, func(ctx context.Context, in netWorthInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("exclude_spam", moralisapi.Or(in.ExcludeSpam, true)).
		Set("exclude_unverified_contracts", moralisapi.Or(in.ExcludeUnverifiedContracts, true)).
		Set("max_token_inactivity", moralisapi.Or(in.MaxTokenInactivity, 1)).
		Set("min_pair_side_liquidity_usd", moralisapi.Or(in.MinPairSideLiquidityUSD, 1000)).
		Opt("chains", in.Chains)
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "net-worth"), q)
})

type profitabilitySummaryInput struct {
	Address string `json:"address" description:"Wallet address."`
	Chain   string `json:"chain,omitempty" description:"Chain to query."`
	Days    string `json:"days,omitempty" description:"Timeframe: all, 7, 30, 60, or 90."`
}

var walletProfitabilitySummary = tool.New(tool.Spec{
	Name:        "portfolio_wallet_profitability_summary",
	Title:       "Wallet Profitability Summary",
	Description: "Get wallet profitability summary (total P&L, trade volume).",
	Parallel:    true,
}, func(ctx context.Context, in profitabilitySummaryInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("days", cmp.Or(in.Days, "all"))
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "profitability", "summary"), q)
})

type profitabilityInput struct {
	Address        string   `json:"address" description:"Wallet address."`
	Chain          string   `json:"chain,omitempty" description:"Chain to query."`
	Days           string   `json:"days,omitempty" description:"Timeframe: all, 7, 30, 60, or 90."`
	TokenAddresses []string `json:"token_addresses,omitempty" description:"Filter by token addresses."`
}

var walletProfitability = tool.New(tool.Spec{
	Name:        "portfolio_wallet_profitability",
	Title:       "Wallet Profitability Breakdown",
	Description: "Get per-token profitability breakdown for a wallet.",
	Parallel:    true,
}, func(ctx context.Context, in profitabilityInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("days", cmp.Or(in.Days, "all")).
		Opt("token_addresses", in.TokenAddresses)
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "profitability"), q)
})

// chainInput is the input of tools taking only a wallet and a chain.
type chainInput struct {
	Address string `json:"address" description:"Wallet address."`
	Chain   string `json:"chain,omitempty" description:"Chain to query."`
}

var walletStats = tool.New(tool.Spec{
	Name:        "portfolio_wallet_stats",
	Title:       "Wallet Stats",
	Description: "Get wallet stats (NFT count, collections, transactions).",
	Parallel:    true,
}, func(ctx context.Context, in chainInput) (tool.Result, error) {
	q := moralisapi.Query{}.Set("chain", cmp.Or(in.Chain, defaultChain))
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "stats"), q)
})

var walletDefiPositions = tool.New(tool.Spec{
	Name:        "portfolio_wallet_defi_positions",
	Title:       "Wallet DeFi Positions",
	Description: "Get DeFi positions for a wallet (liquidity, staking, lending).",
	Parallel:    true,
}, func(ctx context.Context, in chainInput) (tool.Result, error) {
	q := moralisapi.Query{}.Set("chain", cmp.Or(in.Chain, defaultChain))
	return moralisapi.Raw(ctx, moralisapi.Path("wallets", in.Address, "defi", "positions"), q)
})

type nftsInput struct {
	Address           string   `json:"address" description:"Wallet address."`
	Chain             string   `json:"chain,omitempty" description:"Chain to query."`
	Format            string   `json:"format,omitempty" description:"Token ID format: decimal or hex."`
	Limit             int      `json:"limit,omitempty" description:"Results per page."`
	ExcludeSpam       *bool    `json:"exclude_spam,omitempty" description:"Exclude spam NFTs."`
	TokenAddresses    []string `json:"token_addresses,omitempty" description:"Filter by NFT contract addresses."`
	Cursor            string   `json:"cursor,omitempty" description:"Pagination cursor."`
	NormalizeMetadata *bool    `json:"normalize_metadata,omitempty" description:"Normalize metadata."`
	MediaItems        bool     `json:"media_items,omitempty" description:"Include preview media."`
	IncludePrices     bool     `json:"include_prices,omitempty" description:"Include last sale prices."`
}

var walletNFTs = tool.New(tool.Spec{
	Name:        "portfolio_wallet_nfts",
	Title:       "Wallet NFTs",
	Description: "Get NFTs owned by a wallet address.",
	Parallel:    true,
}, func(ctx context.Context, in nftsInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("format", cmp.Or(in.Format, "decimal")).
		Set("limit", cmp.Or(in.Limit, defaultLimit)).
		Set("exclude_spam", moralisapi.Or(in.ExcludeSpam, true)).
		Set("normalizeMetadata", moralisapi.Or(in.NormalizeMetadata, true)).
		Set("media_items", in.MediaItems).
		Set("include_prices", in.IncludePrices).
		Opt("token_addresses", in.TokenAddresses).
		Opt("cursor", in.Cursor)
	return moralisapi.Raw(ctx, moralisapi.Path(in.Address, "nft"), q)
})
