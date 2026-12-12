package enso

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crestalnetwork/intentkit/server/tool"
)

var getNetworks = tool.New(tool.Spec{
	Name:        "enso_get_networks",
	Title:       "Get Networks",
	Description: "Retrieve networks supported by the Enso API",
	Parallel:    true,
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	list, err := networks(ctx)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.JSON(map[string]any{"res": list})
})

type tokensInput struct {
	ChainID      int64  `json:"chainId,omitempty" description:"Chain ID (defaults to Base mainnet)"`
	ProtocolSlug string `json:"protocolSlug,omitempty" description:"Protocol slug, e.g. 'aave-v3'"`
}

var getTokens = tool.New(tool.Spec{
	Name:        "enso_get_tokens",
	Title:       "Get Tokens",
	Description: "Get token info including APY, symbol, address, and underlying tokens.",
	Parallel:    true,
}, func(ctx context.Context, in tokensInput) (tool.Result, error) {
	chainID := cmp.Or(in.ChainID, defaultChainID)
	q := url.Values{"chainId": {chainParam(chainID)}, "page": {"1"}, "includeMetadata": {"true"}}
	if in.ProtocolSlug != "" {
		q.Set("protocolSlug", in.ProtocolSlug)
	}
	var resp struct {
		Data []token `json:"data"`
	}
	if err := get(ctx, "/api/v1/tokens", q, &resp); err != nil {
		return tool.Result{}, err
	}
	// Only yield-bearing tokens are worth the model's attention.
	res := []token{}
	for _, t := range resp.Data {
		if t.APY == nil || *t.APY == 0 {
			continue
		}
		res = append(res, t)
		rememberDecimals(chainID, t.Address, t.Decimals)
		for _, u := range t.UnderlyingTokens {
			rememberDecimals(chainID, u.Address, u.Decimals)
		}
	}
	return tool.JSON(map[string]any{"res": res})
})

type pricesInput struct {
	ChainID int64  `json:"chainId,omitempty" description:"Chain ID"`
	Address string `json:"address,omitempty" description:"Token contract address"`
}

var getPrices = tool.New(tool.Spec{
	Name:        "enso_get_prices",
	Title:       "Get Prices",
	Description: "Get token USD price by chain ID and address.",
	Parallel:    true,
}, func(ctx context.Context, in pricesInput) (tool.Result, error) {
	addr, err := address(cmp.Or(strings.TrimSpace(in.Address), ethAddress))
	if err != nil {
		return tool.Result{}, err
	}
	var price struct {
		Decimals  json.RawMessage `json:"decimals,omitempty"`
		Price     json.RawMessage `json:"price,omitempty"`
		Address   json.RawMessage `json:"address,omitempty"`
		Symbol    json.RawMessage `json:"symbol,omitempty"`
		Timestamp json.RawMessage `json:"timestamp,omitempty"`
		ChainID   json.RawMessage `json:"chainId,omitempty"`
	}
	path := "/api/v1/prices/" + chainParam(cmp.Or(in.ChainID, defaultChainID)) + "/" + addr
	if err := get(ctx, path, nil, &price); err != nil {
		return tool.Result{}, err
	}
	return tool.JSON(price)
})

type bestYieldInput struct {
	TokenSymbol string `json:"token_symbol,omitempty" description:"Token symbol, e.g. 'USDC', 'ETH'"`
	ChainID     int64  `json:"chain_id,omitempty" description:"Chain ID (defaults to Base mainnet)"`
	TopN        int    `json:"top_n,omitempty" description:"Number of top results to return"`
}

type yieldOption struct {
	ProtocolName     string   `json:"protocol_name,omitempty"`
	ProtocolSlug     string   `json:"protocol_slug,omitempty"`
	TokenName        string   `json:"token_name,omitempty"`
	TokenSymbol      string   `json:"token_symbol,omitempty"`
	TokenAddress     string   `json:"token_address,omitempty"`
	PrimaryAddress   string   `json:"primary_address,omitempty"`
	APY              float64  `json:"apy"`
	TVL              *number  `json:"tvl,omitempty"`
	UnderlyingTokens []string `json:"underlying_tokens"`
}

var getBestYield = tool.New(tool.Spec{
	Name:        "enso_get_best_yield",
	Title:       "Get Best Yield",
	Description: "Find best yield options for a token across DeFi protocols, sorted by APY.",
	Parallel:    true,
}, func(ctx context.Context, in bestYieldInput) (tool.Result, error) {
	symbol := cmp.Or(strings.TrimSpace(in.TokenSymbol), "USDC")
	chainID := cmp.Or(in.ChainID, defaultChainID)
	topN := in.TopN
	if topN <= 0 {
		topN = 5
	}
	options, err := yieldOptions(ctx, chainID)
	if err != nil {
		return tool.Result{}, err
	}
	best := []yieldOption{}
	for _, o := range options {
		if strings.EqualFold(o.TokenSymbol, symbol) ||
			slices.ContainsFunc(o.UnderlyingTokens, func(s string) bool { return strings.EqualFold(s, symbol) }) {
			best = append(best, o)
		}
	}
	slices.SortStableFunc(best, func(a, b yieldOption) int { return cmp.Compare(b.APY, a.APY) })
	chainName, err := networkName(ctx, chainID)
	if err != nil || chainName == "" {
		chainName = "Unknown"
	}
	return tool.JSON(map[string]any{
		"best_options": best[:min(topN, len(best))],
		"token_symbol": symbol,
		"chain_id":     chainID,
		"chain_name":   chainName,
	})
})

// Yield options of a chain take one request per protocol, so they are
// fetched a few protocols at a time and shared by every agent for a while;
// an incomplete or failed fetch is retried sooner.
const (
	yieldTTL         = 10 * time.Minute
	yieldConcurrency = 5
	maxYieldChains   = 64
)

type yieldEntry struct {
	mu        sync.Mutex
	options   []yieldOption
	expiresAt time.Time
}

var yieldCache struct {
	mu      sync.Mutex
	byChain map[int64]*yieldEntry
}

// yieldOptions returns every yield-bearing token of a chain's protocols.
func yieldOptions(ctx context.Context, chainID int64) ([]yieldOption, error) {
	yieldCache.mu.Lock()
	e := yieldCache.byChain[chainID]
	if e == nil {
		if yieldCache.byChain == nil || len(yieldCache.byChain) >= maxYieldChains {
			yieldCache.byChain = map[int64]*yieldEntry{}
		}
		e = &yieldEntry{}
		yieldCache.byChain[chainID] = e
	}
	yieldCache.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.options != nil && time.Now().Before(e.expiresAt) {
		return e.options, nil
	}
	options, complete, err := fetchYieldOptions(ctx, chainID)
	if err != nil {
		if e.options == nil {
			return nil, err
		}
		options, complete = e.options, false
	}
	ttl := yieldTTL
	if !complete {
		ttl = retryAfter
	}
	e.options, e.expiresAt = options, time.Now().Add(ttl)
	return options, nil
}

// fetchYieldOptions lists a chain's protocols and their yield-bearing
// tokens. A protocol whose tokens cannot be read is skipped, and the result
// is then reported incomplete.
func fetchYieldOptions(ctx context.Context, chainID int64) (options []yieldOption, complete bool, err error) {
	var protocols []struct {
		Slug string `json:"slug"`
		Name string `json:"name"`
	}
	if err := get(ctx, "/api/v1/protocols", url.Values{"chainId": {chainParam(chainID)}}, &protocols); err != nil {
		return nil, false, err
	}
	var (
		mu     sync.Mutex
		g      errgroup.Group
		failed bool
	)
	options = []yieldOption{}
	g.SetLimit(yieldConcurrency)
	for _, p := range protocols {
		if ctx.Err() != nil {
			break
		}
		g.Go(func() error {
			var resp struct {
				Data []json.RawMessage `json:"data"`
			}
			q := url.Values{"chainId": {chainParam(chainID)}, "protocolSlug": {p.Slug}, "includeMetadata": {"true"}}
			err := get(ctx, "/api/v1/tokens", q, &resp)
			var found []yieldOption
			for _, raw := range resp.Data {
				if o, ok := yieldOf(raw, p.Name, p.Slug); ok {
					found = append(found, o)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			failed = failed || err != nil
			options = append(options, found...)
			return nil
		})
	}
	_ = g.Wait() // per-protocol errors only mark the result incomplete
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if len(protocols) > 0 && len(options) == 0 && failed {
		return nil, false, errors.New("error from Enso API: no protocol tokens could be read")
	}
	// Stable order regardless of which protocol answered first.
	slices.SortStableFunc(options, func(a, b yieldOption) int {
		return cmp.Or(strings.Compare(a.ProtocolSlug, b.ProtocolSlug), strings.Compare(a.TokenAddress, b.TokenAddress))
	})
	return options, !failed, nil
}

// yieldOf converts a token entry with an APY into a yield option; entries
// that do not decode are skipped.
func yieldOf(raw json.RawMessage, protocolName, protocolSlug string) (yieldOption, bool) {
	var t struct {
		token
		TVL *number `json:"tvl"`
	}
	if json.Unmarshal(raw, &t) != nil || t.APY == nil {
		return yieldOption{}, false
	}
	o := yieldOption{
		ProtocolName: protocolName, ProtocolSlug: protocolSlug,
		TokenName: t.Name, TokenSymbol: t.Symbol, TokenAddress: t.Address, PrimaryAddress: t.PrimaryAddress,
		APY: float64(*t.APY), TVL: t.TVL, UnderlyingTokens: []string{},
	}
	for _, u := range t.UnderlyingTokens {
		if u.Symbol != "" {
			o.UnderlyingTokens = append(o.UnderlyingTokens, u.Symbol)
		}
	}
	return o, true
}
