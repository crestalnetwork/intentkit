// Package polymarket browses Polymarket prediction markets (Gamma, CLOB and
// Data APIs) and trades outcome tokens on the CLOB with team wallets:
// orders are EIP-712 signed by the wallet, and authenticated CLOB calls use
// API credentials derived from a wallet signature.
package polymarket

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/wallets"
)

//go:embed polymarket.png
var icon []byte

// API roots; variables so tests can point them at a fake.
var (
	gammaURL = "https://gamma-api.polymarket.com"
	clobURL  = "https://clob.polymarket.com"
	dataURL  = "https://data-api.polymarket.com"
)

// lookupWallet resolves a team wallet for reads; tests replace it. It is
// not onchain.Lookup, which also needs an RPC client the Data API reads do
// not use.
var lookupWallet = wallets.Lookup

func init() {
	tool.Register(&tool.Toolset{
		Name:  "polymarket",
		Title: "Polymarket",
		Description: "Integration with Polymarket prediction market for browsing markets, checking prices, " +
			"and trading outcome tokens",
		Tags:     []string{"Crypto", "Analytics"},
		Wallet:   true,
		Icon:     "polymarket.png",
		IconData: icon,
		Tools: []*tool.Tool{
			searchMarkets, getMarket, getOrderbook, getPriceHistory,
			placeOrder, cancelOrder, getPositions, getOrders, getTrades,
		},
	})
}

// newTool builds a tool limited to calls per minute: per user, or across
// all users when global is set.
func newTool[In any](spec tool.Spec, calls int, global bool, run func(context.Context, In) (tool.Result, error)) *tool.Tool {
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		key := spec.Name
		if !global {
			key = tool.UserKey(ctx, key)
		}
		if err := tool.RateLimit(ctx, key, calls, time.Minute); err != nil {
			return tool.Result{}, err
		}
		return run(ctx, in)
	})
}

// credits is a tool price in credits.
func credits(n int64) decimal.Decimal { return decimal.NewFromInt(n) }

// request performs a call and decodes the JSON response with numbers kept
// verbatim.
func request(ctx context.Context, req tool.Request, out any) error {
	body, err := tool.Do(ctx, tool.ScopeFrom(ctx).Env.HTTP, req)
	if err != nil {
		var he *tool.HTTPError
		if errors.As(err, &he) {
			return apiError{he}
		}
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("decode API response: %w", err)
	}
	return nil
}

// apiError describes a non-2xx response from the Polymarket API.
type apiError struct{ *tool.HTTPError }

func (e apiError) Error() string {
	return fmt.Sprintf("API error %d: %s", e.Status, tool.Truncate(e.Body, 200))
}

func (e apiError) Unwrap() error { return e.HTTPError }

// isClientError reports a 4xx response.
func isClientError(err error) bool {
	var he *tool.HTTPError
	return errors.As(err, &he) && he.Status >= 400 && he.Status < 500
}

func get(ctx context.Context, rawURL string, query url.Values, out any) error {
	return request(ctx, tool.Request{URL: rawURL, Query: query}, out)
}

// obj is a decoded JSON object.
type obj = map[string]any

// pick returns the value of the first present key, or def.
func pick(m obj, def any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return def
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	}
	return ""
}

func num(v any) (float64, bool) {
	f, err := strconv.ParseFloat(str(v), 64)
	return f, err == nil
}

// list returns v as a list of objects: v itself, or the first of keys
// holding one.
func list(v any, keys ...string) []obj {
	if m, ok := v.(obj); ok {
		v = pick(m, nil, keys...)
	}
	items, _ := v.([]any)
	out := make([]obj, 0, len(items))
	for _, it := range items {
		if m, ok := it.(obj); ok {
			out = append(out, m)
		}
	}
	return out
}

// jsonList decodes a list Gamma may send JSON-encoded in a string.
func jsonList(v any) []any {
	if s, ok := v.(string); ok {
		var out []any
		if json.Unmarshal([]byte(s), &out) == nil {
			return out
		}
		return []any{}
	}
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{}
}

func checkRange(name string, v, def, lo, hi int) (int, error) {
	if v == 0 {
		return def, nil
	}
	if v < lo || v > hi {
		return 0, fmt.Errorf("%s must be between %d and %d", name, lo, hi)
	}
	return v, nil
}

type marketSummary struct {
	ConditionID   any    `json:"condition_id"`
	Question      any    `json:"question"`
	Description   string `json:"description"`
	OutcomePrices any    `json:"outcome_prices"`
	Outcomes      any    `json:"outcomes"`
	Volume24h     any    `json:"volume_24h"`
	Liquidity     any    `json:"liquidity"`
	EndDate       any    `json:"end_date"`
	Active        any    `json:"active"`
}

func summarize(m obj) marketSummary {
	desc := []rune(str(m["description"]))
	return marketSummary{
		ConditionID:   pick(m, "", "conditionId"),
		Question:      pick(m, "", "question"),
		Description:   string(desc[:min(len(desc), 200)]),
		OutcomePrices: pick(m, "", "outcomePrices"),
		Outcomes:      pick(m, "", "outcomes"),
		Volume24h:     pick(m, 0, "volume24hr"),
		Liquidity:     pick(m, 0, "liquidity"),
		EndDate:       pick(m, "", "endDate"),
		Active:        pick(m, false, "active"),
	}
}

type searchInput struct {
	Query  string `json:"query,omitempty" description:"Search query text to filter markets by title or description"`
	Tag    string `json:"tag,omitempty" description:"Filter by tag (e.g. 'politics', 'crypto', 'sports')"`
	Active *bool  `json:"active,omitempty" description:"If true, only return active (open) markets"`
	Limit  int    `json:"limit,omitempty" description:"Maximum number of markets to return (1-50)"`
}

var searchMarkets = newTool(tool.Spec{
	Name:  "polymarket_search_markets",
	Title: "Search Markets",
	Description: "Search Polymarket prediction markets by keyword or tag. " +
		"Returns market titles, current probabilities, and trading volumes. " +
		"Use this to discover markets on topics of interest.",
	Price:    credits(1),
	Parallel: true,
}, 300, true, func(ctx context.Context, in searchInput) (tool.Result, error) {
	limit, err := checkRange("limit", in.Limit, 10, 1, 50)
	if err != nil {
		return tool.Result{}, err
	}
	active := in.Active == nil || *in.Active
	n := strconv.Itoa(limit)
	var markets []obj
	switch {
	case in.Query != "":
		// Full-text search lives on public-search; /events ignores text.
		q := url.Values{"q": {in.Query}, "limit_per_type": {n}}
		if active {
			q.Set("events_status", "active")
		}
		if in.Tag != "" {
			q.Set("events_tag", in.Tag)
		}
		var resp obj
		if err := get(ctx, gammaURL+"/public-search", q, &resp); err != nil {
			return tool.Result{}, err
		}
		markets = eventMarkets(list(resp, "events"), active, limit)
	case in.Tag != "":
		// Tags filter events (by slug), not markets.
		q := ranked(n, active)
		q.Set("tag_slug", in.Tag)
		var events any
		if err := get(ctx, gammaURL+"/events", q, &events); err != nil {
			return tool.Result{}, err
		}
		markets = eventMarkets(list(events), active, limit)
	default:
		var resp any
		if err := get(ctx, gammaURL+"/markets", ranked(n, active), &resp); err != nil {
			return tool.Result{}, err
		}
		markets = list(resp)
	}
	out := make([]marketSummary, 0, limit)
	for _, m := range markets[:min(len(markets), limit)] {
		out = append(out, summarize(m))
	}
	return tool.JSON(map[string]any{"markets": out, "count": len(out)})
})

// ranked is the query of a listing by 24h volume; "active" alone does not
// exclude resolved markets, "closed" does.
func ranked(limit string, active bool) url.Values {
	q := url.Values{"limit": {limit}, "order": {"volume24hr"}, "ascending": {"false"}}
	if active {
		q.Set("active", "true")
		q.Set("closed", "false")
	}
	return q
}

// eventMarkets flattens the markets of events, skipping closed ones when
// only active markets are wanted.
func eventMarkets(events []obj, active bool, limit int) []obj {
	var out []obj
	for _, e := range events {
		for _, m := range list(e, "markets") {
			if active && m["closed"] == true {
				continue
			}
			if out = append(out, m); len(out) == limit {
				return out
			}
		}
	}
	return out
}

type tokenPrice struct {
	TokenID       string `json:"token_id"`
	MidpointPrice any    `json:"midpoint_price"`
}

type marketDetail struct {
	ConditionID   any          `json:"condition_id"`
	Question      any          `json:"question"`
	Description   any          `json:"description"`
	Outcomes      []any        `json:"outcomes"`
	OutcomePrices any          `json:"outcome_prices"`
	Tokens        []tokenPrice `json:"tokens"`
	Volume24h     any          `json:"volume_24h"`
	TotalVolume   any          `json:"total_volume"`
	Liquidity     any          `json:"liquidity"`
	EndDate       any          `json:"end_date"`
	Active        any          `json:"active"`
	Closed        any          `json:"closed"`
	NegRisk       any          `json:"neg_risk"`
	MarketSlug    any          `json:"market_slug"`
}

var getMarket = newTool(tool.Spec{
	Name:  "polymarket_get_market",
	Title: "Get Market",
	Description: "Get detailed information about a specific Polymarket prediction market. " +
		"Provide a condition_id or slug. Returns market description, current " +
		"probabilities for each outcome, token IDs needed for trading, " +
		"volume, liquidity, and resolution details.",
	Price:    credits(2),
	Parallel: true,
}, 300, true, func(ctx context.Context, in struct {
	MarketID string `json:"market_id" description:"Market identifier: condition_id (hex string) or market slug. Use condition_id from search results for best accuracy."`
}) (tool.Result, error) {
	m, err := findMarket(ctx, strings.TrimSpace(in.MarketID))
	if err != nil {
		return tool.Result{}, err
	}
	var tokens []string
	for _, t := range jsonList(m["clobTokenIds"]) {
		if s := str(t); s != "" {
			tokens = append(tokens, s)
		}
	}
	prices := make([]tokenPrice, len(tokens))
	var wg sync.WaitGroup
	for i, id := range tokens {
		wg.Go(func() { prices[i] = tokenPrice{TokenID: id, MidpointPrice: midpoint(ctx, id)} })
	}
	wg.Wait()
	return tool.JSON(marketDetail{
		ConditionID:   pick(m, "", "conditionId"),
		Question:      pick(m, "", "question"),
		Description:   pick(m, "", "description"),
		Outcomes:      jsonList(m["outcomes"]),
		OutcomePrices: pick(m, "", "outcomePrices"),
		Tokens:        prices,
		Volume24h:     pick(m, 0, "volume24hr"),
		TotalVolume:   pick(m, 0, "volumeNum"),
		Liquidity:     pick(m, 0, "liquidity"),
		EndDate:       pick(m, "", "endDate"),
		Active:        pick(m, false, "active"),
		Closed:        pick(m, false, "closed"),
		NegRisk:       pick(m, false, "negRisk"),
		MarketSlug:    pick(m, "", "slug"),
	})
})

// findMarket resolves a condition id (0x...), a numeric Gamma id or a slug.
func findMarket(ctx context.Context, id string) (obj, error) {
	var (
		m   obj
		err error
	)
	switch {
	case id == "":
		return nil, errors.New("market_id is required")
	case strings.HasPrefix(id, "0x"):
		var found any
		if err = get(ctx, gammaURL+"/markets", url.Values{"condition_ids": {id}, "limit": {"1"}}, &found); err == nil {
			for _, c := range list(found) {
				if strings.EqualFold(str(c["conditionId"]), id) {
					m = c
				}
			}
		}
	case strings.Trim(id, "0123456789") == "":
		err = get(ctx, gammaURL+"/markets/"+id, nil, &m)
	default:
		err = get(ctx, gammaURL+"/markets/slug/"+url.PathEscape(id), nil, &m)
	}
	if err != nil && !isClientError(err) {
		return nil, err
	}
	if str(m["conditionId"]) == "" {
		return nil, fmt.Errorf("market not found: %s", id)
	}
	return m, nil
}

// midpoint returns a token's midpoint price, or "N/A".
func midpoint(ctx context.Context, tokenID string) any {
	var resp obj
	if err := get(ctx, clobURL+"/midpoint", url.Values{"token_id": {tokenID}}, &resp); err != nil {
		return "N/A"
	}
	return pick(resp, "N/A", "mid")
}

type level struct {
	Price string `json:"price"`
	Size  string `json:"size"`
}

type bookSummary struct {
	BestBid  float64 `json:"best_bid"`
	BestAsk  float64 `json:"best_ask"`
	Spread   float64 `json:"spread"`
	BidDepth int     `json:"bid_depth"`
	AskDepth int     `json:"ask_depth"`
}

var getOrderbook = newTool(tool.Spec{
	Name:  "polymarket_get_orderbook",
	Title: "Get Orderbook",
	Description: "Get the order book (bids and asks) for a Polymarket outcome token. " +
		"Shows current buy and sell orders with prices and sizes. " +
		"Also returns best bid, best ask, spread, and last trade price.",
	Price:    credits(1),
	Parallel: true,
}, 500, true, func(ctx context.Context, in struct {
	TokenID string `json:"token_id" description:"The token ID of the outcome to get order book for. Get token IDs from the get_market tool."`
}) (tool.Result, error) {
	var book struct {
		Bids           []level `json:"bids"`
		Asks           []level `json:"asks"`
		TickSize       any     `json:"tick_size"`
		LastTradePrice any     `json:"last_trade_price"`
	}
	if err := get(ctx, clobURL+"/book", url.Values{"token_id": {in.TokenID}}, &book); err != nil {
		return tool.Result{}, err
	}
	// The CLOB lists both sides worst first; show the best levels first.
	px := func(l level) float64 { f, _ := strconv.ParseFloat(l.Price, 64); return f }
	slices.SortStableFunc(book.Bids, func(a, b level) int { return cmp.Compare(px(b), px(a)) })
	slices.SortStableFunc(book.Asks, func(a, b level) int { return cmp.Compare(px(a), px(b)) })
	s := bookSummary{BidDepth: len(book.Bids), AskDepth: len(book.Asks)}
	if len(book.Bids) > 0 {
		s.BestBid = px(book.Bids[0])
	}
	if len(book.Asks) > 0 {
		s.BestAsk = px(book.Asks[0])
	}
	if s.BestBid != 0 && s.BestAsk != 0 {
		s.Spread = math.Round((s.BestAsk-s.BestBid)*1e4) / 1e4
	}
	top := func(l []level) []level { return append([]level{}, l[:min(len(l), 10)]...) }
	return tool.JSON(struct {
		TokenID        string      `json:"token_id"`
		Bids           []level     `json:"bids"`
		Asks           []level     `json:"asks"`
		Summary        bookSummary `json:"summary"`
		TickSize       any         `json:"tick_size"`
		LastTradePrice any         `json:"last_trade_price"`
	}{in.TokenID, top(book.Bids), top(book.Asks), s, cmp.Or(book.TickSize, any("0.01")), cmp.Or(book.LastTradePrice, any("N/A"))})
})

// historyIntervals maps the tool's intervals to the CLOB's.
var historyIntervals = map[string]string{"1h": "1h", "1d": "1d", "1w": "1w", "1m": "1m", "all": "max"}

type historyPoint struct {
	Timestamp any `json:"timestamp"`
	Price     any `json:"price"`
}

var getPriceHistory = newTool(tool.Spec{
	Name:  "polymarket_get_price_history",
	Title: "Get Price History",
	Description: "Get historical price data for a Polymarket outcome token. " +
		"Returns time-series data showing how the probability has changed. " +
		"Useful for analyzing trends and making informed trading decisions.",
	Price:    credits(2),
	Parallel: true,
}, 300, true, func(ctx context.Context, in struct {
	TokenID  string `json:"token_id" description:"The token ID of the outcome to get price history for. Get token IDs from the get_market tool."`
	Interval string `json:"interval,omitempty" description:"Time interval for price history" enum:"1h,1d,1w,1m,all"`
	Fidelity int    `json:"fidelity,omitempty" description:"Number of data points to return (1-500)"`
}) (tool.Result, error) {
	interval := cmp.Or(in.Interval, "1d")
	apiInterval, ok := historyIntervals[interval]
	if !ok {
		return tool.Result{}, fmt.Errorf("interval must be one of 1h, 1d, 1w, 1m, all")
	}
	fidelity, err := checkRange("fidelity", in.Fidelity, 60, 1, 500)
	if err != nil {
		return tool.Result{}, err
	}
	var resp any
	q := url.Values{"market": {in.TokenID}, "interval": {apiInterval}, "fidelity": {strconv.Itoa(fidelity)}}
	if err := get(ctx, clobURL+"/prices-history", q, &resp); err != nil {
		return tool.Result{}, err
	}
	points := []historyPoint{}
	var prices []float64
	for _, p := range list(resp, "history") {
		pt := historyPoint{Timestamp: pick(p, "", "t"), Price: pick(p, "", "p")}
		points = append(points, pt)
		if f, ok := num(pt.Price); ok {
			prices = append(prices, f)
		}
	}
	out := map[string]any{"token_id": in.TokenID, "interval": interval, "data_points": len(points), "history": points}
	if len(prices) > 0 {
		out["summary"] = map[string]float64{
			"current": prices[len(prices)-1],
			"high":    slices.Max(prices),
			"low":     slices.Min(prices),
			"change":  math.Round((prices[len(prices)-1]-prices[0])*1e4) / 1e4,
		}
	}
	return tool.JSON(out)
})

type walletInput struct {
	WalletAddress string `json:"wallet_address" description:"Address of the team wallet to use. Must be one of the wallet addresses listed in your system prompt."`
}

var getPositions = newTool(tool.Spec{
	Name:  "polymarket_get_positions",
	Title: "Get Positions",
	Description: "Get current Polymarket positions (holdings). " +
		"Shows all outcome tokens held with quantities and current market values.",
	Price:    credits(5),
	Parallel: true,
}, 30, false, func(ctx context.Context, in walletInput) (tool.Result, error) {
	// Read-only: the wallet must be the team's, but no signing right is
	// needed. Positions belong to the funds holder (the Safe of a Safe).
	w, err := lookupWallet(ctx, tool.ScopeFrom(ctx), in.WalletAddress)
	if err != nil {
		return tool.Result{}, err
	}
	var resp any
	if err := get(ctx, dataURL+"/positions", url.Values{"user": {cmp.Or(w.Address(), in.WalletAddress)}}, &resp); err != nil {
		return tool.Result{}, err
	}
	if m, ok := resp.(obj); ok {
		resp = []any{m}
	}
	positions := list(resp)
	if len(positions) == 0 {
		return tool.JSON(map[string]any{"wallet_address": in.WalletAddress, "positions": []any{}, "message": "No open positions found"})
	}
	out := make([]map[string]any, len(positions))
	for i, p := range positions {
		out[i] = map[string]any{
			"market":        pick(p, "", "market", "conditionId"),
			"title":         pick(p, "", "title"),
			"token_id":      pick(p, "", "asset", "tokenId"),
			"side":          pick(p, "", "side", "outcome"),
			"size":          pick(p, 0, "size", "amount"),
			"avg_price":     pick(p, "", "avgPrice"),
			"current_value": pick(p, "", "currentValue"),
			"pnl":           pick(p, "", "pnl", "cashPnl"),
		}
	}
	return tool.JSON(map[string]any{"wallet_address": in.WalletAddress, "positions": out, "count": len(out)})
})
