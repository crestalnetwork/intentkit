// Package carv queries on-chain data in natural language, token info and
// prices, and crypto news through the CARV API.
package carv

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed carv.webp
var icon []byte

// baseURL is the CARV API root; a variable so tests can point it at a fake.
var baseURL = "https://interface.carv.io"

func init() {
	tool.Register(&tool.Toolset{
		Name:        "carv",
		Title:       "CARV",
		Description: "Configuration for the CARV tool.",
		Tags:        []string{"Analytics", "Crypto"},
		Web3:        true,
		Icon:        "carv.webp",
		IconData:    icon,
		Available:   func(env *tool.Env) bool { return env.Config.Tools.Carv != "" },
		Tools:       []*tool.Tool{onchainQuery, tokenInfoAndPrice, fetchNews},
	})
}

// call performs a CARV API request and returns the response's "data"
// object (or the whole object when it has none). Numbers are kept as
// json.Number so large on-chain values survive unchanged.
func call(ctx context.Context, method, path string, query url.Values, body any) (map[string]any, error) {
	env := tool.ScopeFrom(ctx).Env
	raw, err := tool.Do(ctx, env.HTTP, tool.Request{
		Method:  method,
		URL:     baseURL + path,
		Query:   query,
		Body:    body,
		Headers: map[string]string{"Authorization": env.Config.Tools.Carv},
	})
	if err != nil {
		var he *tool.HTTPError
		if errors.As(err, &he) {
			return nil, fmt.Errorf("CARV API error (%d): %s", he.Status, errorMessage(he.Body))
		}
		return nil, fmt.Errorf("CARV API request failed: %w", err)
	}
	var resp map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&resp); err != nil {
		return nil, fmt.Errorf("failed to parse JSON response: %w", err)
	}
	if e, ok := resp["error"]; ok && e != nil {
		return nil, fmt.Errorf("CARV API error: %s", stringify(e))
	}
	data, ok := resp["data"]
	if !ok {
		return resp, nil
	}
	m, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unexpected CARV API response: %s", tool.Truncate(string(raw), 300))
	}
	return m, nil
}

// errorMessage extracts the "error" member of a JSON error body.
func errorMessage(body string) string {
	var m map[string]any
	if json.Unmarshal([]byte(body), &m) == nil && m["error"] != nil {
		return stringify(m["error"])
	}
	return body
}

func stringify(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

type onchainInput struct {
	Question string `json:"question" description:"Natural language question about on-chain data"`
	Chain    string `json:"chain" description:"Target blockchain" enum:"ethereum,base,bitcoin,solana"`
}

var onchainQuery = tool.New(tool.Spec{
	Name:  "carv_onchain_query",
	Title: "On-Chain Query",
	Description: "Query on-chain data from Ethereum, Base, Bitcoin, or Solana using natural language. " +
		"Supports block info, transaction details, and aggregate analytics. " +
		"Only these four chains are supported; infer the target chain from user query.",
	Parallel: true,
}, func(ctx context.Context, in onchainInput) (tool.Result, error) {
	unit, ok := chainUnits[strings.ToLower(strings.TrimSpace(in.Chain))]
	if !ok {
		return tool.Result{}, fmt.Errorf("unsupported chain %q: use ethereum, base, bitcoin or solana", in.Chain)
	}
	data, err := call(ctx, http.MethodPost, "/ai-agent-backend/sql_query_by_llm", nil,
		map[string]string{"question": in.Question})
	if err != nil {
		return tool.Result{}, err
	}
	normalizeUnit(data, unit)
	setDefault(data, "success", true)
	return tool.JSON(data)
})

// nativeUnit is a chain's native token: its decimals and ticker.
type nativeUnit struct {
	decimals int32
	ticker   string
}

var chainUnits = map[string]nativeUnit{
	"ethereum": {18, "ETH"},
	"base":     {18, "ETH"},
	"solana":   {9, "SOL"},
	"bitcoin":  {8, "BTC"},
}

// normalizeUnit rewrites the "value" column from base units into the
// chain's native token (e.g. wei to "1.5 ETH").
func normalizeUnit(data map[string]any, unit nativeUnit) {
	cols, _ := data["column_infos"].([]any)
	idx := -1
	for i, c := range cols {
		if c == "value" {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	rows, _ := data["rows"].([]any)
	for _, r := range rows {
		row, _ := r.(map[string]any)
		items, _ := row["items"].([]any)
		if len(items) <= idx {
			continue
		}
		s, ok := numText(items[idx])
		if !ok {
			continue
		}
		d, err := decimal.NewFromString(s)
		if err != nil {
			continue // leave values that are not numbers untouched
		}
		items[idx] = d.Shift(-unit.decimals).String() + " " + unit.ticker
	}
}

type tokenInfoInput struct {
	Ticker    string   `json:"ticker" description:"Token ticker symbol (e.g., 'eth', 'btc')"`
	TokenName string   `json:"token_name" description:"Token name (e.g., 'ethereum', 'bitcoin')"`
	Amount    *float64 `json:"amount,omitempty" description:"Token amount for value calculation (optional)"`
}

var tokenInfoAndPrice = tool.New(tool.Spec{
	Name:  "carv_token_info_and_price",
	Title: "Token Information and Price",
	Description: "Get token info and current USD price from CARV by ticker or name. " +
		"Returns metadata including symbol, platform, tags, and contract addresses.",
	Parallel: true,
}, func(ctx context.Context, in tokenInfoInput) (tool.Result, error) {
	if in.Ticker == "" {
		return tool.Result{}, errors.New("ticker is null. Please provide the specific ticker symbol")
	}
	const path = "/ai-agent-backend/token_info"
	data, err := call(ctx, http.MethodGet, path, url.Values{"ticker": {in.Ticker}}, nil)
	if err != nil {
		return tool.Result{}, err
	}
	// Retry with the token name when the ticker yields no price.
	p, ok := price(data)
	if !ok || p == 0 {
		fallback := strings.Join(strings.Fields(strings.ToLower(in.TokenName)), "-")
		if fallback != "" {
			data, err = call(ctx, http.MethodGet, path, url.Values{"ticker": {fallback}}, nil)
			if err != nil {
				return tool.Result{}, err
			}
			if p, ok = price(data); ok && p == 0 {
				return tool.Result{}, errors.New("failed to fetch token price from CARV API with fallback")
			}
		}
	}
	if ok {
		amount := 1.0
		if in.Amount != nil {
			amount = *in.Amount
		}
		setDefault(data, "additional_info", fmt.Sprintf("%s %s is worth $%s",
			strconv.FormatFloat(amount, 'f', -1, 64), strings.ToUpper(in.Ticker),
			strconv.FormatFloat(math.Round(amount*p*100)/100, 'f', -1, 64)))
	}
	return tool.JSON(data)
})

// price returns the numeric "price" member of a token info response.
func price(data map[string]any) (float64, bool) {
	s, ok := numText(data["price"])
	if !ok {
		return 0, false
	}
	p, err := strconv.ParseFloat(s, 64)
	return p, err == nil
}

// setDefault sets m[key] unless the API response already has it, like
// Python's {key: v, **result}.
func setDefault(m map[string]any, key string, v any) {
	if _, ok := m[key]; !ok {
		m[key] = v
	}
}

// numText returns the text of a decoded JSON number or string.
func numText(v any) (string, bool) {
	switch v := v.(type) {
	case json.Number:
		return v.String(), true
	case string:
		return strings.TrimSpace(v), true
	}
	return "", false
}

var fetchNews = tool.New(tool.Spec{
	Name:        "carv_fetch_news",
	Title:       "Fetch News",
	Description: "Fetch latest news articles from CARV API with title, URL, and summary.",
	Parallel:    true,
}, func(ctx context.Context, _ tool.NoInput) (tool.Result, error) {
	data, err := call(ctx, http.MethodGet, "/ai-agent-backend/news", nil, nil)
	if err != nil {
		return tool.Result{}, err
	}
	if _, ok := data["infos"].([]any); !ok {
		return tool.Result{}, errors.New("news data from CARV API is missing the 'infos' list or has incorrect format")
	}
	return tool.JSON(data)
})
