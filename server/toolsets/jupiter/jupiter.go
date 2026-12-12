// Package jupiter checks Solana token prices and swap quotes on the Jupiter
// aggregator. It never signs or sends transactions.
package jupiter

import (
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed jupiter.png
var icon []byte

// API roots; variables so tests can point them at a fake.
var (
	quoteURL = "https://api.jup.ag/swap/v1"
	priceURL = "https://api.jup.ag/price/v3"
)

func init() {
	tool.Register(&tool.Toolset{
		Name:        "jupiter",
		Title:       "Jupiter Solana Integration",
		Description: "Swap and Price Check on Solana via Jupiter Aggregator",
		Tags:        []string{"Crypto", "DeFi"},
		Web3:        true,
		Icon:        "jupiter.png",
		IconData:    icon,
		Tools:       []*tool.Tool{getPrice, getQuote},
	})
}

// solMint is wrapped SOL; the price API is keyed by mint.
const solMint = "So11111111111111111111111111111111111111112"

// commonTokens maps well-known symbols to their mints.
var commonTokens = map[string]string{
	"SOL":  solMint,
	"USDC": "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v",
	"USDT": "Es9vMFrzcCERmJfrF4H2FYD4KCoNkY11McCe8BenwNYB",
	"BONK": "DezXAZ8z7PnrnRJjz3wXBoRgixCa6xjnB7YaB1pPB263",
	"JUP":  "JUPyiwrYJFskUPiHa7hkeR8VUtAeFoSYbKedZNsDvCN",
	"WIF":  "EKpQGSJtjMFqKZ9KQanSqErztviRPzJV8nDCZpQq8Yn9",
	"RAY":  "4k3Dyjzvzp8eMZWUXbBCjEvwSkkk59S5iCNLY3QrkX6R",
}

// symbols is the reverse of commonTokens.
var symbols = func() map[string]string {
	m := make(map[string]string, len(commonTokens))
	for sym, mint := range commonTokens {
		m[mint] = sym
	}
	return m
}()

// resolveMint maps a known symbol to its mint; anything else is returned
// as given.
func resolveMint(s string) string {
	if mint, ok := commonTokens[strings.ToUpper(s)]; ok {
		return mint
	}
	return s
}

type priceInput struct {
	IDs string `json:"ids" description:"Comma-separated token symbols or mint addresses"`
}

var getPrice = tool.New(tool.Spec{
	Name:        "jupiter_get_price",
	Title:       "Jupiter Price Check",
	Description: "Get the current price of Solana tokens in USD using Jupiter Price API.",
	Parallel:    true,
}, func(ctx context.Context, in priceInput) (tool.Result, error) {
	var ids []string
	for _, t := range strings.Split(in.IDs, ",") {
		if t = strings.TrimSpace(t); t != "" {
			ids = append(ids, resolveMint(t))
		}
	}
	if len(ids) == 0 {
		return tool.Result{}, errors.New("ids must name at least one token")
	}
	var data map[string]json.RawMessage
	err := tool.DoJSON(ctx, tool.Request{URL: priceURL, Query: url.Values{"ids": {strings.Join(ids, ",")}}}, &data)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error fetching price: %w", err)
	}
	// The v3 response is the id map itself; older shapes wrap it in "data".
	if raw, ok := data["data"]; ok && data[solMint] == nil {
		var inner map[string]json.RawMessage
		if json.Unmarshal(raw, &inner) == nil {
			data = inner
		}
	}
	rows := []string{"| Token | Price (USD) |\n| :--- | :--- |"}
	for _, id := range orderedKeys(data, ids) {
		var info *struct {
			USDPrice any `json:"usdPrice"`
		}
		if json.Unmarshal(data[id], &info) != nil || info == nil {
			continue // not a token entry
		}
		rows = append(rows, fmt.Sprintf("| %s | %s |", displayName(id), formatPrice(info.USDPrice)))
	}
	if len(rows) == 1 {
		return tool.Text(fmt.Sprintf("No valid price data returned for %s.", in.IDs)), nil
	}
	return tool.Text(strings.Join(rows, "\n")), nil
})

// orderedKeys lists the requested ids found in data first, then any other
// keys sorted.
func orderedKeys(data map[string]json.RawMessage, ids []string) []string {
	seen := make(map[string]bool, len(data))
	var keys []string
	for _, id := range ids {
		if _, ok := data[id]; ok && !seen[id] {
			seen[id] = true
			keys = append(keys, id)
		}
	}
	var rest []string
	for k := range data {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(keys, rest...)
}

func displayName(mint string) string {
	if sym, ok := symbols[mint]; ok {
		return "**" + sym + "**"
	}
	if len(mint) <= 8 {
		return "`" + mint + "`"
	}
	return "`" + mint[:4] + "..." + mint[len(mint)-4:] + "`"
}

// formatPrice shows two decimals from $1 up and up to ten below.
func formatPrice(v any) string {
	var f float64
	switch p := v.(type) {
	case nil:
		return "*Not Found*"
	case float64:
		f = p
	case string:
		var err error
		if f, err = strconv.ParseFloat(p, 64); err != nil {
			return "$" + p
		}
	default:
		return fmt.Sprintf("$%v", p)
	}
	if f >= 1 {
		whole, frac, _ := strings.Cut(strconv.FormatFloat(f, 'f', 2, 64), ".")
		return "$" + groupDigits(whole) + "." + frac
	}
	s := strings.TrimRight(strconv.FormatFloat(f, 'f', 10, 64), "0")
	return "$" + strings.TrimSuffix(s, ".")
}

// groupDigits inserts thousands separators into an integer string; other
// strings are returned unchanged.
func groupDigits(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return sign + s
	}
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return sign + b.String()
}

type quoteInput struct {
	InputMint   string `json:"input_mint" description:"Token to swap FROM (symbol or mint address)"`
	OutputMint  string `json:"output_mint" description:"Token to swap TO (symbol or mint address)"`
	Amount      int64  `json:"amount" description:"Amount in atomic units"`
	SlippageBps *int   `json:"slippage_bps,omitempty" description:"Slippage in basis points"`
}

var getQuote = tool.New(tool.Spec{
	Name:        "jupiter_get_quote",
	Title:       "Jupiter Swap Quote",
	Description: "Get a swap quote from Jupiter. Returns best route and estimated output. Does NOT execute.",
	Parallel:    true,
}, func(ctx context.Context, in quoteInput) (tool.Result, error) {
	if in.Amount <= 0 {
		return tool.Result{}, errors.New("amount must be a positive number of atomic units")
	}
	slippage := 50
	if in.SlippageBps != nil {
		slippage = *in.SlippageBps
	}
	inMint, outMint := resolveMint(in.InputMint), resolveMint(in.OutputMint)
	var quote struct {
		InAmount       string `json:"inAmount"`
		OutAmount      string `json:"outAmount"`
		PriceImpactPct any    `json:"priceImpactPct"`
	}
	err := tool.DoJSON(ctx, tool.Request{
		URL: quoteURL + "/quote",
		Query: url.Values{
			"inputMint":   {inMint},
			"outputMint":  {outMint},
			"amount":      {strconv.FormatInt(in.Amount, 10)},
			"slippageBps": {strconv.Itoa(slippage)},
		},
	}, &quote)
	if err != nil {
		return tool.Result{}, fmt.Errorf("error fetching quote: %w", err)
	}
	impact := "unknown"
	switch v := quote.PriceImpactPct.(type) {
	case string:
		impact = v
	case float64:
		impact = strconv.FormatFloat(v, 'f', -1, 64)
	}
	return tool.Text(fmt.Sprintf("### 🪐 Jupiter Swap Quote\n\n"+
		"- **Swap**: %s **%s** ➡️ %s **%s**\n"+
		"- **Price Impact**: `%s%%`\n"+
		"- **Slippage**: %s%%\n"+
		"\n> *Note: This is a quote only. No transaction was signed.*",
		groupDigits(cmp.Or(quote.InAmount, "0")), tokenName(inMint), groupDigits(cmp.Or(quote.OutAmount, "0")), tokenName(outMint),
		impact, strconv.FormatFloat(float64(slippage)/100, 'f', -1, 64))), nil
})

// tokenName is the symbol of a known mint, or a shortened mint.
func tokenName(mint string) string {
	if sym, ok := symbols[mint]; ok {
		return sym
	}
	return "`" + mint[:min(4, len(mint))] + "...`"
}
