// Package cryptocompare provides crypto prices, rankings, exchanges,
// trading signals and news from the CryptoCompare API.
package cryptocompare

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed cryptocompare.png
var icon []byte

// baseURL is the CryptoCompare API root; a variable so tests can point it
// at a fake.
var baseURL = "https://min-api.cryptocompare.com"

func init() {
	tool.Register(&tool.Toolset{
		Name:  "cryptocompare",
		Title: "CryptoCompare",
		Description: "Integration with CryptoCompare API providing cryptocurrency market data, price " +
			"information, and crypto news with rate limiting capabilities",
		Tags:      []string{"Analytics", "Crypto"},
		Web3:      true,
		Icon:      "cryptocompare.png",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.CryptoCompare != "" },
		Tools:     []*tool.Tool{fetchNews, fetchPrice, fetchTradingSignals, fetchTopMarketCap, fetchTopExchanges, fetchTopVolume},
	})
}

// News output is capped: the API returns 50 full articles per call.
const (
	maxArticles  = 20
	maxBodyBytes = 500
)

// limited builds a tool whose calls first draw on an hourly per-agent
// quota, as the Python tools did.
func limited[In any](spec tool.Spec, quota int, fn func(context.Context, In) (tool.Result, error)) *tool.Tool {
	return tool.New(spec, func(ctx context.Context, in In) (tool.Result, error) {
		key := spec.Name + ":agent:" + tool.ScopeFrom(ctx).Agent.ID
		if err := tool.RateLimit(ctx, key, quota, time.Hour); err != nil {
			return tool.Result{}, err
		}
		return fn(ctx, in)
	})
}

// get calls a CryptoCompare endpoint and decodes the response into out.
// CryptoCompare reports most errors as HTTP 200 with Response "Error".
func get(ctx context.Context, path string, q url.Values, out any) error {
	env := tool.ScopeFrom(ctx).Env
	body, err := tool.Do(ctx, env.HTTP, tool.Request{
		URL:     baseURL + path,
		Query:   q,
		Headers: map[string]string{"Authorization": "Bearer " + env.Config.Tools.CryptoCompare},
	})
	if err != nil {
		return err
	}
	// Only bodies holding an "Error" JSON value (escaped quotes inside
	// article text cannot match) pay for a second decode.
	if bytes.Contains(body, []byte(`"Error"`)) {
		var status struct{ Response, Message string }
		if json.Unmarshal(body, &status) == nil && status.Response == "Error" {
			return fmt.Errorf("CryptoCompare API error: %s", status.Message)
		}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode upstream response: %w", err)
	}
	return nil
}

// flexString decodes a JSON string or number (ids come as either).
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		s = string(b) // a number literal
	}
	*f = flexString(s)
	return nil
}

// upper normalizes a symbol argument.
func upper(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

// clampLimit applies the default of 10 and the 1-100 range.
func clampLimit(n int) int {
	if n <= 0 {
		return 10
	}
	return min(n, 100)
}

type newsInput struct {
	Token string `json:"token" description:"Token symbol (e.g., BTC, ETH)"`
}

type article struct {
	ID          flexString `json:"id"`
	PublishedOn int64      `json:"published_on"`
	Title       string     `json:"title"`
	URL         string     `json:"url"`
	Body        string     `json:"body"`
	Tags        string     `json:"tags"`
	Categories  string     `json:"categories"`
	Source      string     `json:"source"`
}

var fetchNews = limited(tool.Spec{
	Name:        "cryptocompare_fetch_news",
	Title:       "Fetch News",
	Description: "Fetch latest crypto news for a specific token.",
	Parallel:    true,
}, 5, func(ctx context.Context, in newsInput) (tool.Result, error) {
	var resp struct {
		Data []article `json:"Data"`
	}
	if err := get(ctx, "/data/v2/news/", url.Values{"categories": {upper(in.Token)}}, &resp); err != nil {
		return tool.Result{}, fmt.Errorf("failed to fetch news: %w", err)
	}
	out := resp.Data[:min(len(resp.Data), maxArticles)]
	for i := range out {
		out[i].Body = tool.Truncate(out[i].Body, maxBodyBytes)
	}
	if out == nil {
		out = []article{}
	}
	return tool.JSON(out)
})

type priceInput struct {
	FromSymbol string   `json:"from_symbol" description:"Base crypto symbol (e.g., BTC, ETH)"`
	ToSymbols  []string `json:"to_symbols" description:"Target currency symbols (e.g., [USD, EUR])"`
}

type price struct {
	FromSymbol string  `json:"from_symbol"`
	ToSymbol   string  `json:"to_symbol"`
	Price      float64 `json:"price"`
}

var fetchPrice = limited(tool.Spec{
	Name:        "cryptocompare_fetch_price",
	Title:       "Fetch Price",
	Description: "Fetch real-time crypto prices in multiple currencies.",
	Parallel:    true,
}, 10, func(ctx context.Context, in priceInput) (tool.Result, error) {
	from := upper(in.FromSymbol)
	var tos []string
	for _, s := range in.ToSymbols {
		if s = upper(s); s != "" {
			tos = append(tos, s)
		}
	}
	if len(tos) == 0 {
		tos = []string{"USD"}
	}
	var resp map[string]json.RawMessage
	q := url.Values{"fsym": {from}, "tsyms": {strings.Join(tos, ",")}}
	if err := get(ctx, "/data/price", q, &resp); err != nil {
		return tool.Result{}, fmt.Errorf("failed to fetch price: %w", err)
	}
	out := []price{}
	for _, to := range tos {
		var p float64
		if raw, ok := resp[to]; ok && json.Unmarshal(raw, &p) == nil {
			out = append(out, price{FromSymbol: from, ToSymbol: to, Price: p})
		}
	}
	return tool.JSON(out)
})

type signalsInput struct {
	FromSymbol string `json:"from_symbol" description:"Crypto symbol (e.g., BTC)"`
}

type signal struct {
	Symbol      string  `json:"symbol"`
	Indicator   string  `json:"indicator"`
	Value       float64 `json:"value"`
	Signal      string  `json:"signal"`
	Description string  `json:"description"`
}

var fetchTradingSignals = limited(tool.Spec{
	Name:        "cryptocompare_fetch_trading_signals",
	Title:       "Fetch Trading Signals",
	Description: "Fetch latest trading signals for a cryptocurrency.",
	Parallel:    true,
}, 5, func(ctx context.Context, in signalsInput) (tool.Result, error) {
	from := upper(in.FromSymbol)
	var resp struct {
		Data map[string]json.RawMessage `json:"Data"`
	}
	if err := get(ctx, "/data/tradingsignals/intotheblock/latest", url.Values{"fsym": {from}}, &resp); err != nil {
		return tool.Result{}, fmt.Errorf("failed to fetch trading signals: %w", err)
	}
	out := []signal{}
	for name, raw := range resp.Data {
		// Only indicator objects carry a sentiment; ids and timestamps are skipped.
		var ind struct {
			Sentiment   *string `json:"sentiment"`
			Score       float64 `json:"score"`
			Description string  `json:"description"`
		}
		if json.Unmarshal(raw, &ind) != nil || ind.Sentiment == nil {
			continue
		}
		out = append(out, signal{Symbol: from, Indicator: name, Value: ind.Score, Signal: *ind.Sentiment, Description: ind.Description})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Indicator < out[j].Indicator })
	return tool.JSON(out)
})

type topInput struct {
	ToSymbol string `json:"to_symbol,omitempty" description:"Quote currency symbol"`
	Limit    int    `json:"limit,omitempty" description:"Number of results (max 100)"`
}

type currency struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Symbol    string  `json:"symbol"`
	FullName  string  `json:"full_name"`
	MarketCap float64 `json:"market_cap"`
	Volume24h float64 `json:"volume24h"`
	Price     float64 `json:"price"`
	Change24h float64 `json:"change24h"`
}

// fetchTop reads a top-list endpoint (market cap or volume ranking).
func fetchTop(ctx context.Context, label, path string, in topInput) (tool.Result, error) {
	to := cmp.Or(upper(in.ToSymbol), "USD")
	var resp struct {
		Data []struct {
			CoinInfo struct {
				ID       flexString `json:"Id"`
				Name     string     `json:"Name"`
				FullName string     `json:"FullName"`
			} `json:"CoinInfo"`
			Raw map[string]struct {
				MarketCap float64 `json:"MKTCAP"`
				Volume24h float64 `json:"VOLUME24HOUR"`
				Price     float64 `json:"PRICE"`
				Change24h float64 `json:"CHANGEPCT24HOUR"`
			} `json:"RAW"`
		} `json:"Data"`
	}
	q := url.Values{"limit": {strconv.Itoa(clampLimit(in.Limit))}, "tsym": {to}}
	if err := get(ctx, path, q, &resp); err != nil {
		return tool.Result{}, fmt.Errorf("failed to fetch %s: %w", label, err)
	}
	out := make([]currency, 0, len(resp.Data))
	for _, item := range resp.Data {
		raw := item.Raw[to]
		out = append(out, currency{
			ID: string(item.CoinInfo.ID), Name: item.CoinInfo.Name, Symbol: item.CoinInfo.Name,
			FullName: item.CoinInfo.FullName, MarketCap: raw.MarketCap, Volume24h: raw.Volume24h,
			Price: raw.Price, Change24h: raw.Change24h,
		})
	}
	return tool.JSON(out)
}

var fetchTopMarketCap = limited(tool.Spec{
	Name:        "cryptocompare_fetch_top_market_cap",
	Title:       "Fetch Top Market Cap",
	Description: "Fetch top cryptocurrencies ranked by market cap.",
	Parallel:    true,
}, 5, func(ctx context.Context, in topInput) (tool.Result, error) {
	return fetchTop(ctx, "top market cap", "/data/top/mktcapfull", in)
})

var fetchTopVolume = limited(tool.Spec{
	Name:        "cryptocompare_fetch_top_volume",
	Title:       "Fetch Top Volume",
	Description: "Fetch top cryptocurrencies ranked by 24h trading volume.",
	Parallel:    true,
}, 5, func(ctx context.Context, in topInput) (tool.Result, error) {
	return fetchTop(ctx, "top volume", "/data/top/totalvolfull", in)
})

type exchangesInput struct {
	FromSymbol string `json:"from_symbol" description:"Base crypto symbol (e.g., BTC)"`
	ToSymbol   string `json:"to_symbol,omitempty" description:"Quote currency symbol"`
	Limit      int    `json:"limit,omitempty" description:"Number of results (max 100)"`
}

type exchange struct {
	Exchange    string  `json:"exchange"`
	FromSymbol  string  `json:"from_symbol"`
	ToSymbol    string  `json:"to_symbol"`
	Volume24h   float64 `json:"volume24h"`
	Volume24hTo float64 `json:"volume24h_to"`
}

// maxExchangesLimit is the API's own cap on the exchanges ranking.
const maxExchangesLimit = 50

var fetchTopExchanges = limited(tool.Spec{
	Name:        "cryptocompare_fetch_top_exchanges",
	Title:       "Fetch Top Exchanges",
	Description: "Fetch top exchanges for a crypto pair, ranked by volume.",
	Parallel:    true,
}, 5, func(ctx context.Context, in exchangesInput) (tool.Result, error) {
	from := upper(in.FromSymbol)
	to := cmp.Or(upper(in.ToSymbol), "USD")
	limit := clampLimit(in.Limit)
	var resp struct {
		Data []struct {
			Exchange    string  `json:"exchange"`
			Volume24h   float64 `json:"volume24h"`
			Volume24hTo float64 `json:"volume24hTo"`
		} `json:"Data"`
	}
	q := url.Values{"fsym": {from}, "tsym": {to}, "limit": {strconv.Itoa(min(limit, maxExchangesLimit))}}
	if err := get(ctx, "/data/top/exchanges", q, &resp); err != nil {
		return tool.Result{}, fmt.Errorf("failed to fetch top exchanges: %w", err)
	}
	data := resp.Data[:min(len(resp.Data), limit)]
	out := make([]exchange, 0, len(data))
	for _, item := range data {
		out = append(out, exchange{Exchange: item.Exchange, FromSymbol: from, ToSymbol: to,
			Volume24h: item.Volume24h, Volume24hTo: item.Volume24hTo})
	}
	return tool.JSON(out)
})
