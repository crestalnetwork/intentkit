// Package dapplooker fetches market data and on-chain analytics for AI
// agent tokens from DappLooker.
package dapplooker

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed dapplooker.jpg
var icon []byte

// marketURL is the DappLooker market endpoint; a variable so tests can
// point it at a fake.
var marketURL = "https://api.dapplooker.com/v1/crypto-market/"

func init() {
	tool.Register(&tool.Toolset{
		Name:  "dapplooker",
		Title: "DappLooker",
		Description: "Retrieve comprehensive market data and analytics for AI agent tokens using DappLooker. " +
			"This API specializes in AI-focused crypto projects and may not provide data for general " +
			"cryptocurrencies like BTC or ETH.",
		Tags:      []string{"Analytics", "Crypto"},
		Web3:      true,
		Icon:      "dapplooker.jpg",
		IconData:  icon,
		Available: func(env *tool.Env) bool { return env.Config.Tools.DappLooker != "" },
		Tools:     []*tool.Tool{tokenData},
	})
}

// majorTokens are well-known non-AI tokens DappLooker does not track.
var majorTokens = map[string]bool{
	"btc": true, "eth": true, "sol": true, "bitcoin": true, "ethereum": true,
	"solana": true, "bnb": true, "xrp": true, "ada": true, "doge": true,
}

type tokenDataInput struct {
	TokenTickers   string `json:"token_tickers,omitempty" description:"Comma-separated token tickers (e.g., 'aixbt,vader')."`
	TokenAddresses string `json:"token_addresses,omitempty" description:"Comma-separated token contract addresses."`
	Chain          string `json:"chain,omitempty" description:"Blockchain network (e.g., base, ethereum)."`
}

var tokenData = tool.New(tool.Spec{
	Name:  "dapplooker_token_data",
	Title: "AI Token Data",
	Description: "Fetch AI agent token market data from DappLooker. " +
		"Query by ticker or contract address. Provide token_tickers or token_addresses.",
	Price:    decimal.NewFromInt(10),
	Parallel: true,
}, func(ctx context.Context, in tokenDataInput) (tool.Result, error) {
	chain := cmp.Or(in.Chain, "base")
	if in.TokenTickers == "" && in.TokenAddresses == "" {
		return tool.Result{}, errors.New("either token_tickers or token_addresses must be provided")
	}
	if in.TokenAddresses == "" && majorTokens[strings.ToLower(in.TokenTickers)] {
		return tool.Text(fmt.Sprintf("The token '%s' is not an AI agent token and is not tracked by DappLooker. "+
			"DappLooker specializes in AI agent tokens like 'aixbt', 'vader', and other AI-focused crypto projects. "+
			"Please try querying for an AI agent token instead.", in.TokenTickers)), nil
	}
	env := tool.ScopeFrom(ctx).Env
	q := url.Values{"api_key": {env.Config.Tools.DappLooker}, "chain": {chain}}
	if in.TokenTickers != "" {
		q.Set("token_tickers", in.TokenTickers)
	}
	if in.TokenAddresses != "" {
		q.Set("token_addresses", in.TokenAddresses)
	}
	body, err := tool.Do(ctx, env.HTTP, tool.Request{URL: marketURL, Query: q})
	if err != nil {
		return tool.Result{}, fmt.Errorf("error retrieving token data: %w", redact(err))
	}
	tokens, err := parseTokens(body)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error processing token data: %w", err)
	}
	if len(tokens) == 0 {
		kind := "addresses"
		if in.TokenAddresses == "" {
			kind = "tickers"
		}
		value := cmp.Or(in.TokenTickers, in.TokenAddresses)
		return tool.Text(fmt.Sprintf("No results found for %s: '%s' on chain '%s'. This may be because:\n"+
			"1. The token is not an AI agent token tracked by DappLooker\n"+
			"2. The token ticker or address is incorrect\n"+
			"3. The token exists on a different blockchain than '%s'\n\n"+
			"DappLooker specializes in AI agent tokens like 'aixbt', 'vader', and other AI-focused crypto projects.",
			kind, value, chain, chain)), nil
	}
	return tool.Text(format(tokens)), nil
})

// redact drops the request URL from transport errors: its query carries
// the API key.
func redact(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s request failed: %w", ue.Op, ue.Err)
	}
	return err
}

// parseTokens extracts the token list from {"success":..,"data":[..]}. The
// API has been seen to return the JSON double-encoded as a string, and a
// bare object or list instead of the envelope.
func parseTokens(body []byte) ([]any, error) {
	v, err := decode(body)
	if err != nil {
		return nil, err
	}
	if s, ok := v.(string); ok {
		if v, err = decode([]byte(s)); err != nil {
			return nil, err
		}
	}
	if m, ok := v.(map[string]any); ok {
		if d, ok := m["data"]; ok {
			v = d
		}
	}
	switch d := v.(type) {
	case []any:
		return d, nil
	case map[string]any:
		return []any{d}, nil
	case nil:
		return nil, nil
	default:
		return nil, fmt.Errorf("unexpected data format received from API: %T", v)
	}
}

// decode parses JSON keeping numbers verbatim, so prices print as the API
// sent them.
func decode(b []byte) (any, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	err := dec.Decode(&v)
	return v, err
}

func obj(m map[string]any, key string) map[string]any {
	o, _ := m[key].(map[string]any)
	return o
}

// fieldOr formats m[key] for display, def when absent.
func fieldOr(m map[string]any, key, def string) string {
	switch v := m[key].(type) {
	case nil:
		return def
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// put writes format with the fields of m named by keys ("Unknown" when
// absent).
func put(b *strings.Builder, m map[string]any, format string, keys ...string) {
	args := make([]any, len(keys))
	for i, k := range keys {
		args[i] = fieldOr(m, k, "Unknown")
	}
	fmt.Fprintf(b, format, args...)
}

// putIf writes a one-field line only when the field is present.
func putIf(b *strings.Builder, m map[string]any, format, key string) {
	if m[key] != nil {
		put(b, m, format, key)
	}
}

// format renders the token list as Markdown, section by section like the
// Python tool.
func format(tokens []any) string {
	var b strings.Builder
	b.WriteString("# AI Agent Token Market Data\n\n")
	for _, t := range tokens {
		token, ok := t.(map[string]any)
		if !ok {
			continue
		}
		info := obj(token, "token_info")
		metrics := obj(token, "token_metrics")
		tech := obj(token, "technical_indicators")
		holders := obj(token, "token_holder_insights")
		smart := obj(token, "smart_money_insights")
		dev := obj(token, "dev_wallet_insights")

		put(&b, info, "## %s (%s)\nChain: %s\nEcosystem: %s\nContract: %s\n", "name", "symbol", "chain", "ecosystem", "ca")
		if s, _ := info["handle"].(string); s != "" {
			fmt.Fprintf(&b, "Handle: %s\n", s)
		}
		if s, _ := info["description"].(string); s != "" {
			fmt.Fprintf(&b, "Description: %s\n", s)
		}
		b.WriteString("\n")

		if len(metrics) > 0 {
			b.WriteString("### Market Metrics\n")
			put(&b, metrics, "Price: $%s\nMarket Cap: $%s\nFully Diluted Value: $%s\n24h Volume: $%s\nTotal Liquidity: $%s\n",
				"usd_price", "mcap", "fdv", "volume_24h", "total_liquidity")
			put(&b, metrics, "Price Change 1h: %s%%\nPrice Change 24h: %s%%\nPrice Change 7d: %s%%\nPrice Change 30d: %s%%\n",
				"price_change_percentage_1h", "price_change_percentage_24h", "price_change_percentage_7d", "price_change_percentage_30d")
			put(&b, metrics, "Volume Change 7d: %s%%\nVolume Change 30d: %s%%\nMarket Cap Change 7d: %s%%\nMarket Cap Change 30d: %s%%\n",
				"volume_change_percentage_7d", "volume_change_percentage_30d", "mcap_change_percentage_7d", "mcap_change_percentage_30d")
			put(&b, metrics, "24h High: $%s\nAll-Time High: $%s\n\n", "price_high_24h", "price_ath")
		}

		if len(tech) > 0 {
			b.WriteString("### Technical Indicators\n")
			put(&b, tech, "Support: $%s\nResistance: $%s\nRSI: %s\nSMA: $%s\n\n", "support", "resistance", "rsi", "sma")
		}

		if len(holders) > 0 {
			b.WriteString("### Token Holder Insights\n")
			putIf(&b, holders, "Total Holders: %s\n", "total_holder_count")
			put(&b, holders, "Holder Change 24h: %s%%\n", "holder_count_change_percentage_24h")
			putIf(&b, holders, "Wallets Holding 50%%: %s\n", "fifty_percentage_holding_wallet_count")
			put(&b, holders, "First 100 Buyers Initial: %s (%s%%)\n", "first_100_buyers_initial_bought", "first_100_buyers_initial_bought_percentage")
			put(&b, holders, "First 100 Buyers Current: %s (%s%%)\n", "first_100_buyers_current_holding", "first_100_buyers_current_holding_percentage")
			put(&b, holders, "Top 10 Holders: %s (%s%%)\n", "top_10_holder_balance", "top_10_holder_percentage")
			put(&b, holders, "Top 50 Holders: %s (%s%%)\n", "top_50_holder_balance", "top_50_holder_percentage")
			put(&b, holders, "Top 100 Holders: %s (%s%%)\n\n", "top_100_holder_balance", "top_100_holder_percentage")
		}

		if len(smart) > 0 {
			b.WriteString("### Smart Money Insights\n")
			put(&b, smart, "Top 25 Holders Buy 24h: %s\nTop 25 Holders Sell 24h: %s\n\n", "top_25_holder_buy_24h", "top_25_holder_sold_24h")
		}

		if len(dev) > 0 {
			b.WriteString("### Developer Wallet Insights\n")
			put(&b, dev, "Developer Wallet: %s\n", "wallet_address")
			putIf(&b, dev, "Wallet Balance: %s\n", "wallet_balance")
			putIf(&b, dev, "Wallet Holding %%: %s%%\n", "dev_wallet_total_holding_percentage")
			putIf(&b, dev, "Outflow Txs 24h: %s\n", "dev_wallet_outflow_txs_count_24h")
			putIf(&b, dev, "Outflow Amount 24h: %s\n", "dev_wallet_outflow_amount_24h")
			fmt.Fprintf(&b, "Fresh Wallet: %s\nDev Has Sold: %s\n",
				fieldOr(dev, "fresh_wallet", "false"), fieldOr(dev, "dev_sold", "false"))
			put(&b, dev, "Dev Sold %%: %s%%\nBundle Wallet Count: %s\nBundle Supply %%: %s%%\n\n",
				"dev_sold_percentage", "bundle_wallet_count", "bundle_wallet_supply_percentage")
		}

		if len(metrics) > 0 {
			b.WriteString("### Supply Information\n")
			put(&b, metrics, "Circulating Supply: %s\nTotal Supply: %s\n\n", "circulating_supply", "total_supply")
		}

		putIf(&b, token, "Last Updated: %s\n\n", "last_updated_at")
		b.WriteString("---\n\n")
	}
	return strings.TrimSpace(b.String())
}
