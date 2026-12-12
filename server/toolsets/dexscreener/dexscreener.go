// Package dexscreener looks up DEX trading pairs (price, volume, liquidity)
// on the public DexScreener API.
package dexscreener

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed dexscreener.png
var icon []byte

// baseURL is the DexScreener API; a variable so tests can point it at a fake.
var baseURL = "https://api.dexscreener.com"

const (
	// maxSearchResults caps search results.
	maxSearchResults = 25
	// maxTokensBatch is the most addresses one tokens request accepts.
	maxTokensBatch = 30
	// DexScreener allows 300 requests per minute on these endpoints, across
	// all users.
	callLimit  = 300
	callWindow = time.Minute
)

const disclaimer = "Results may include unofficial or malicious tokens. " +
	"If ambiguous, ask user for exact token address. Advise verifying legitimacy via official links."

func init() {
	tool.Register(&tool.Toolset{
		Name:        "dexscreener",
		Title:       "Dexscreener",
		Description: "Integration with DexScreener API, enabling crypto token pair information",
		Tags:        []string{"Analytics", "DeFi"},
		Web3:        true,
		Icon:        "dexscreener.png",
		IconData:    icon,
		Tools:       []*tool.Tool{searchToken, getPairInfo, getTokenPairs, getTokensInfo},
	})
}

type token struct {
	Address string `json:"address,omitempty"`
	Name    string `json:"name,omitempty"`
	Symbol  string `json:"symbol,omitempty"`
}

type buysSells struct {
	Buys  *int64 `json:"buys,omitempty"`
	Sells *int64 `json:"sells,omitempty"`
}

type txns struct {
	M5  *buysSells `json:"m5,omitempty"`
	H1  *buysSells `json:"h1,omitempty"`
	H6  *buysSells `json:"h6,omitempty"`
	H24 *buysSells `json:"h24,omitempty"`
}

// windows holds per-timeframe values (volume, price change).
type windows struct {
	M5  *float64 `json:"m5,omitempty"`
	H1  *float64 `json:"h1,omitempty"`
	H6  *float64 `json:"h6,omitempty"`
	H24 *float64 `json:"h24,omitempty"`
}

type liquidity struct {
	USD   *float64 `json:"usd,omitempty"`
	Base  *float64 `json:"base,omitempty"`
	Quote *float64 `json:"quote,omitempty"`
}

type link struct {
	Label string `json:"label,omitempty"`
	Type  string `json:"type,omitempty"`
	URL   string `json:"url,omitempty"`
}

type pairInfo struct {
	ImageURL string `json:"imageUrl,omitempty"`
	Websites []link `json:"websites,omitempty"`
	Socials  []link `json:"socials,omitempty"`
}

// pair keeps the fields of a DexScreener pair the model needs.
type pair struct {
	ChainID       string     `json:"chainId,omitempty"`
	DexID         string     `json:"dexId,omitempty"`
	URL           string     `json:"url,omitempty"`
	PairAddress   string     `json:"pairAddress,omitempty"`
	Labels        []string   `json:"labels,omitempty"`
	BaseToken     token      `json:"baseToken,omitzero"`
	QuoteToken    token      `json:"quoteToken,omitzero"`
	PriceNative   string     `json:"priceNative,omitempty"`
	PriceUSD      string     `json:"priceUsd,omitempty"`
	Txns          *txns      `json:"txns,omitempty"`
	Volume        *windows   `json:"volume,omitempty"`
	PriceChange   *windows   `json:"priceChange,omitempty"`
	Liquidity     *liquidity `json:"liquidity,omitempty"`
	FDV           *float64   `json:"fdv,omitempty"`
	MarketCap     *float64   `json:"marketCap,omitempty"`
	PairCreatedAt *int64     `json:"pairCreatedAt,omitempty"`
	Info          *pairInfo  `json:"info,omitempty"`
}

func (p *pair) liquidityUSD() float64 {
	if p.Liquidity == nil || p.Liquidity.USD == nil {
		return 0
	}
	return *p.Liquidity.USD
}

func (p *pair) volume(timeframe string) float64 {
	if p.Volume == nil {
		return 0
	}
	var v *float64
	switch timeframe {
	case "5_minutes":
		v = p.Volume.M5
	case "1_hour":
		v = p.Volume.H1
	case "6_hour":
		v = p.Volume.H6
	default:
		v = p.Volume.H24
	}
	if v == nil {
		return 0
	}
	return *v
}

// sortDesc orders pairs by key, largest first, keeping ties in API order.
func sortDesc(pairs []*pair, key func(*pair) float64) {
	slices.SortStableFunc(pairs, func(a, b *pair) int { return cmp.Compare(key(b), key(a)) })
}

// newTool builds a read-only DexScreener tool guarded by its global limit.
func newTool[In any](spec tool.Spec, run func(context.Context, In) (tool.Result, error)) *tool.Tool {
	spec.Parallel = true
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		if err := tool.RateLimit(ctx, spec.Name, callLimit, callWindow); err != nil {
			return tool.Result{}, err
		}
		return run(ctx, in)
	})
}

// getJSON calls one endpoint and decodes its body. A field holding a scalar
// of an unexpected type is left empty so one odd pair does not fail the
// response; a changed object or array shape still fails.
func getJSON(ctx context.Context, path string, query url.Values, out any) error {
	body, err := tool.Do(ctx, tool.ScopeFrom(ctx).Env.HTTP, tool.Request{URL: baseURL + path, Query: query})
	if err != nil {
		var httpErr *tool.HTTPError
		if errors.As(err, &httpErr) {
			return fmt.Errorf("DexScreener API request failed with status %d: %s", httpErr.Status, httpErr.Body)
		}
		return fmt.Errorf("failed to connect to DexScreener API: %w", err)
	}
	err = json.Unmarshal(body, out)
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" && typeErr.Value != "object" && typeErr.Value != "array" {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to parse DexScreener API response: %w", err)
	}
	return nil
}

// getPairs fetches a token endpoint, which returns a bare array of pairs.
func getPairs(ctx context.Context, path string) ([]*pair, error) {
	var pairs []*pair
	if err := getJSON(ctx, path, nil, &pairs); err != nil {
		return nil, err
	}
	return nonNil(pairs), nil
}

func nonNil(pairs []*pair) []*pair {
	return slices.DeleteFunc(pairs, func(p *pair) bool { return p == nil })
}

// blank reports a required argument that is empty.
func blank(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is required", name)
	}
	return nil
}

// noResults is the informational reply when nothing matched.
func noResults(queryInfo, reason string, extra map[string]any) (tool.Result, error) {
	out := map[string]any{
		"message":    "No results found for the query. Reason: " + reason + ".",
		"query_info": queryInfo,
		"pairs":      []any{},
	}
	maps.Copy(out, extra)
	return tool.JSON(out)
}

type searchInput struct {
	Query           string `json:"query" description:"Token symbol, name, address, or $TICKER for exact match"`
	SortBy          string `json:"sort_by,omitempty" description:"Sort by 'liquidity' (default) or 'volume'" enum:"liquidity,volume"`
	VolumeTimeframe string `json:"volume_timeframe,omitempty" description:"Volume timeframe when sorting by volume" enum:"5_minutes,1_hour,6_hour,24_hour"`
}

var searchToken = newTool(tool.Spec{
	Name:  "dexscreener_search_token",
	Title: "Search Token",
	Description: fmt.Sprintf("Search DexScreener for token pairs by symbol, name, address, or $TICKER. "+
		"Returns top %d results sorted by liquidity or volume.", maxSearchResults),
}, func(ctx context.Context, in searchInput) (tool.Result, error) {
	sortBy := cmp.Or(in.SortBy, "liquidity")
	if sortBy != "liquidity" && sortBy != "volume" {
		return tool.Result{}, fmt.Errorf("invalid sort_by %q: use 'liquidity' or 'volume'", in.SortBy)
	}
	timeframe := cmp.Or(in.VolumeTimeframe, "24_hour")
	if !slices.Contains([]string{"5_minutes", "1_hour", "6_hour", "24_hour"}, timeframe) {
		return tool.Result{}, fmt.Errorf("invalid volume_timeframe %q: use 5_minutes, 1_hour, 6_hour or 24_hour",
			in.VolumeTimeframe)
	}

	search, ticker, address := in.Query, "", false
	switch {
	case strings.HasPrefix(in.Query, "0x"):
		address = true
	case strings.HasPrefix(in.Query, "$"):
		search = in.Query[1:]
		ticker = search
	}
	if err := blank("query", search); err != nil {
		return tool.Result{}, err
	}
	var resp struct {
		Pairs []*pair `json:"pairs"`
	}
	if err := getJSON(ctx, "/latest/dex/search", url.Values{"q": {search}}, &resp); err != nil {
		return tool.Result{}, err
	}
	pairs := nonNil(resp.Pairs)
	if len(pairs) == 0 {
		return noResults(in.Query, "returned null or empty for pairs", nil)
	}

	switch {
	case ticker != "":
		pairs = slices.DeleteFunc(pairs, func(p *pair) bool { return !strings.EqualFold(p.BaseToken.Symbol, ticker) })
		if len(pairs) == 0 {
			return noResults(in.Query, fmt.Sprintf("no match for ticker '$%s'", strings.ToUpper(ticker)), nil)
		}
	case address:
		pairs = slices.DeleteFunc(pairs, func(p *pair) bool {
			return !strings.EqualFold(p.PairAddress, search) &&
				!strings.EqualFold(p.BaseToken.Address, search) &&
				!strings.EqualFold(p.QuoteToken.Address, search)
		})
		if len(pairs) == 0 {
			return noResults(in.Query, fmt.Sprintf("no match for address '%s'", search), nil)
		}
	}

	if sortBy == "volume" {
		sortDesc(pairs, func(p *pair) float64 { return p.volume(timeframe) })
	} else {
		sortDesc(pairs, (*pair).liquidityUSD)
	}
	return tool.JSON(map[string]any{
		"disclaimer": disclaimer,
		"pairs":      pairs[:min(maxSearchResults, len(pairs))],
	})
})

type pairInput struct {
	ChainID     string `json:"chain_id" description:"Blockchain chain ID (e.g., ethereum, solana, bsc)"`
	PairAddress string `json:"pair_address" description:"Trading pair contract address"`
}

var getPairInfo = newTool(tool.Spec{
	Name:        "dexscreener_get_pair_info",
	Title:       "Get Pair Info",
	Description: "Get detailed trading pair info (price, volume, liquidity, market cap) by chain ID and pair address.",
}, func(ctx context.Context, in pairInput) (tool.Result, error) {
	if err := cmp.Or(blank("chain_id", in.ChainID), blank("pair_address", in.PairAddress)); err != nil {
		return tool.Result{}, err
	}
	// The endpoint wraps the pair in {"pairs": [...]} (older responses also
	// carry a "pair" object).
	var resp struct {
		Pair  *pair   `json:"pair"`
		Pairs []*pair `json:"pairs"`
	}
	path := "/latest/dex/pairs/" + url.PathEscape(in.ChainID) + "/" + url.PathEscape(in.PairAddress)
	if err := getJSON(ctx, path, nil, &resp); err != nil {
		return tool.Result{}, err
	}
	p := resp.Pair
	if p == nil {
		if i := slices.IndexFunc(resp.Pairs, func(p *pair) bool { return p != nil }); i >= 0 {
			p = resp.Pairs[i]
		}
	}
	if p == nil {
		return noResults(in.ChainID+"/"+in.PairAddress, "pair not found", nil)
	}
	return tool.JSON(map[string]any{"pair": p, "chain_id": in.ChainID, "pair_address": in.PairAddress})
})

type tokenPairsInput struct {
	ChainID      string `json:"chain_id" description:"Blockchain chain ID (e.g., ethereum, solana, bsc)"`
	TokenAddress string `json:"token_address" description:"Token contract address"`
}

var getTokenPairs = newTool(tool.Spec{
	Name:        "dexscreener_get_token_pairs",
	Title:       "Get Token Pairs",
	Description: "Find all trading pairs for a token by chain ID and token address.",
}, func(ctx context.Context, in tokenPairsInput) (tool.Result, error) {
	if err := cmp.Or(blank("chain_id", in.ChainID), blank("token_address", in.TokenAddress)); err != nil {
		return tool.Result{}, err
	}
	pairs, err := getPairs(ctx, "/token-pairs/v1/"+url.PathEscape(in.ChainID)+"/"+url.PathEscape(in.TokenAddress))
	if err != nil {
		return tool.Result{}, err
	}
	if len(pairs) == 0 {
		return noResults(in.ChainID+"/"+in.TokenAddress, "no trading pairs found for this token", nil)
	}
	sortDesc(pairs, (*pair).liquidityUSD)
	return tool.JSON(map[string]any{
		"pairs":         pairs,
		"chain_id":      in.ChainID,
		"token_address": in.TokenAddress,
		"total_pairs":   len(pairs),
	})
})

type tokensInfoInput struct {
	ChainID        string   `json:"chain_id" description:"Blockchain chain ID (e.g., ethereum, solana, bsc)"`
	TokenAddresses []string `json:"token_addresses" description:"List of token contract addresses (max 30)"`
}

var getTokensInfo = newTool(tool.Spec{
	Name:  "dexscreener_get_tokens_info",
	Title: "Get Tokens Info",
	Description: fmt.Sprintf("Get trading pair info for multiple tokens (up to %d) by chain ID and addresses.",
		maxTokensBatch),
}, func(ctx context.Context, in tokensInfoInput) (tool.Result, error) {
	if err := blank("chain_id", in.ChainID); err != nil {
		return tool.Result{}, err
	}
	if len(in.TokenAddresses) == 0 {
		return tool.Result{}, errors.New("at least one token address is required")
	}
	if len(in.TokenAddresses) > maxTokensBatch {
		return tool.Result{}, fmt.Errorf("maximum %d token addresses allowed", maxTokensBatch)
	}
	addresses := make([]string, 0, len(in.TokenAddresses))
	escaped := make([]string, 0, len(in.TokenAddresses))
	for _, a := range in.TokenAddresses {
		if !slices.Contains(addresses, a) {
			addresses = append(addresses, a)
			escaped = append(escaped, url.PathEscape(a))
		}
	}
	pairs, err := getPairs(ctx, "/tokens/v1/"+url.PathEscape(in.ChainID)+"/"+strings.Join(escaped, ","))
	if err != nil {
		return tool.Result{}, err
	}
	queryInfo := fmt.Sprintf("%s - %d tokens", in.ChainID, len(addresses))
	if len(pairs) == 0 {
		return noResults(queryInfo, "no trading pairs found for any of the specified tokens", map[string]any{
			"chain_id": in.ChainID, "requested_addresses": addresses,
			"tokens_data": map[string]any{}, "found_tokens": 0, "total_pairs": 0,
		})
	}
	// Group pairs under each requested token they trade (as base or quote).
	requested := make(map[string]bool, len(addresses))
	for _, a := range addresses {
		requested[strings.ToLower(a)] = true
	}
	tokens := map[string][]*pair{}
	for _, p := range pairs {
		base, quote := strings.ToLower(p.BaseToken.Address), strings.ToLower(p.QuoteToken.Address)
		if requested[base] {
			tokens[base] = append(tokens[base], p)
		}
		if requested[quote] && quote != base {
			tokens[quote] = append(tokens[quote], p)
		}
	}
	for _, ps := range tokens {
		sortDesc(ps, (*pair).liquidityUSD)
	}
	return tool.JSON(map[string]any{
		"tokens_data":         tokens,
		"chain_id":            in.ChainID,
		"requested_addresses": addresses,
		"found_tokens":        len(tokens),
		"total_pairs":         len(pairs),
	})
})
