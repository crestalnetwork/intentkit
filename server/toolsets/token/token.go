// Package token analyzes ERC20 tokens (prices, transfers, analytics,
// search) with the Moralis API. Responses are passed through to the model
// as JSON.
package token

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/moralisapi"
)

//go:embed moralis.png
var icon []byte

// Defaults of the Python tools.
const (
	defaultChain = "eth"
	defaultLimit = 100
	defaultOrder = "DESC"
)

// planNotice explains a 403 from the premium search endpoint.
const planNotice = "This API requires a Moralis Business plan or Enterprise plan. " +
	"Please ensure your API key is associated with the appropriate plan."

func init() {
	tool.Register(&tool.Toolset{
		Name:        "token",
		Title:       "Token Tools",
		Description: "Token analysis tools powered by Moralis API",
		Tags:        []string{"Analytics", "Crypto"},
		Web3:        true,
		Icon:        "moralis.png",
		IconData:    icon,
		Available:   moralisapi.Available,
		Tools:       []*tool.Tool{tokenPrice, erc20Transfers, tokenSearch, tokenAnalytics},
	})
}

type priceInput struct {
	Address                 string `json:"address" description:"Token contract address."`
	Chain                   string `json:"chain,omitempty" description:"Chain to query, e.g. 'eth', 'bsc', 'polygon'."`
	Include                 string `json:"include,omitempty" description:"Set to 'percent_change' for 24hr change."`
	Exchange                string `json:"exchange,omitempty" description:"Exchange name or address."`
	ToBlock                 int64  `json:"to_block,omitempty" description:"Block number for price check."`
	MaxTokenInactivity      int    `json:"max_token_inactivity,omitempty" description:"Max inactive days to exclude."`
	MinPairSideLiquidityUSD int64  `json:"min_pair_side_liquidity_usd,omitempty" description:"Min liquidity in USD."`
}

var tokenPrice = tool.New(tool.Spec{
	Name:        "token_price",
	Title:       "ERC20 Token Price",
	Description: "Get token price in native currency and USD.",
	Parallel:    true,
}, func(ctx context.Context, in priceInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Opt("include", in.Include).
		Opt("exchange", in.Exchange).
		Opt("to_block", in.ToBlock).
		Opt("max_token_inactivity", in.MaxTokenInactivity).
		Opt("min_pair_side_liquidity_usd", in.MinPairSideLiquidityUSD)
	return moralisapi.Raw(ctx, moralisapi.Path("erc20", in.Address, "price"), q)
})

type transfersInput struct {
	Address           string   `json:"address" description:"Wallet address."`
	Chain             string   `json:"chain,omitempty" description:"Chain to query, e.g. 'eth', 'bsc', 'polygon'."`
	ContractAddresses []string `json:"contract_addresses,omitempty" description:"Filter by contract addresses."`
	FromBlock         int64    `json:"from_block,omitempty" description:"Minimum block number."`
	ToBlock           int64    `json:"to_block,omitempty" description:"Maximum block number."`
	FromDate          string   `json:"from_date,omitempty" description:"Start date filter."`
	ToDate            string   `json:"to_date,omitempty" description:"End date filter."`
	Limit             int      `json:"limit,omitempty" description:"Page size."`
	Order             string   `json:"order,omitempty" description:"Sort order: ASC or DESC."`
	Cursor            string   `json:"cursor,omitempty" description:"Pagination cursor."`
}

var erc20Transfers = tool.New(tool.Spec{
	Name:        "token_erc20_transfers",
	Title:       "ERC20 Token Transfers",
	Description: "Get ERC20 token transfers for a wallet address.",
	Parallel:    true,
}, func(ctx context.Context, in transfersInput) (tool.Result, error) {
	q := moralisapi.Query{}.
		Set("chain", cmp.Or(in.Chain, defaultChain)).
		Set("limit", cmp.Or(in.Limit, defaultLimit)).
		Set("order", cmp.Or(in.Order, defaultOrder)).
		Opt("contract_addresses", in.ContractAddresses).
		Opt("from_block", in.FromBlock).
		Opt("to_block", in.ToBlock).
		Opt("from_date", in.FromDate).
		Opt("to_date", in.ToDate).
		Opt("cursor", in.Cursor)
	return moralisapi.Raw(ctx, moralisapi.Path(in.Address, "erc20", "transfers"), q)
})

type searchInput struct {
	Query              string   `json:"query" description:"Token address, name, or symbol."`
	Chains             []string `json:"chains,omitempty" description:"Chains to search, e.g. 'eth', 'bsc'."`
	Limit              int      `json:"limit,omitempty" description:"Max results."`
	IsVerifiedContract *bool    `json:"is_verified_contract,omitempty" description:"Filter verified contracts only."`
}

var tokenSearch = tool.New(tool.Spec{
	Name:        "token_search",
	Title:       "Token Search (Premium)",
	Description: "Search tokens by address, name, or symbol. Requires Moralis Business plan.",
	Parallel:    true,
}, func(ctx context.Context, in searchInput) (tool.Result, error) {
	if in.Query == "" {
		return tool.Result{}, errors.New("query is required")
	}
	q := moralisapi.Query{}.
		Set("query", in.Query).
		Opt("chains", strings.Join(in.Chains, ",")).
		Opt("limit", in.Limit).
		Opt("isVerifiedContract", in.IsVerifiedContract)
	res, err := moralisapi.Raw(ctx, "/tokens/search", q)
	if he, ok := errors.AsType[*tool.HTTPError](err); ok && he.Status == http.StatusForbidden {
		return res, fmt.Errorf("%w. %s", err, planNotice)
	}
	return res, err
})

type analyticsInput struct {
	Address string `json:"address" description:"Token address."`
	Chain   string `json:"chain,omitempty" description:"Chain to query, e.g. 'eth', 'bsc', 'polygon'."`
}

var tokenAnalytics = tool.New(tool.Spec{
	Name:        "token_analytics",
	Title:       "Token Analytics",
	Description: "Get token analytics: trading volume, buyers/sellers, and liquidity.",
	Parallel:    true,
}, func(ctx context.Context, in analyticsInput) (tool.Result, error) {
	q := moralisapi.Query{}.Set("chain", cmp.Or(in.Chain, defaultChain))
	return moralisapi.Raw(ctx, moralisapi.Path("tokens", in.Address, "analytics"), q)
})
