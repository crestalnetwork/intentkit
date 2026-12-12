package cnstock

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// maxQuoteSymbols caps a quote call; one upstream request serves them all.
const maxQuoteSymbols = 50

// quoteTTL shares live quotes briefly to absorb retry storms.
const quoteTTL = 10 * time.Second

// quoteColumns are the spot-table columns the Python tool kept, in order,
// with their East Money fields.
var quoteColumns = append(slices.Clone(spotColumns),
	column{"换手率", "f8", 38, asNumber},
	column{"市盈率-动态", "f9", 52, asNumber},
	column{"市净率", "f23", 46, asNumber},
	column{"总市值", "f20", 45, asCap},
	column{"流通市值", "f21", 44, asCap},
)

type quoteInput struct {
	Symbols []string `json:"symbols" description:"List of A-share codes (e.g. ['600519', '000001']). Max 50 per call."`
}

var getQuote = newTool(tool.Spec{
	Name:  "cn_stock_get_quote",
	Title: "Get Quote",
	Description: "Get real-time spot quote for one or more A-share stocks. " +
		"Returns price, change %, volume, turnover, P/E, P/B, and market cap. " +
		"Use 6-digit codes such as '600519' or '000001'.",
}, func(ctx context.Context, in quoteInput) (tool.Result, error) {
	if len(in.Symbols) == 0 || len(in.Symbols) > maxQuoteSymbols {
		return tool.Result{}, fmt.Errorf("validation error: symbols must hold 1 to %d codes", maxQuoteSymbols)
	}
	var syms []symbol // in the requested order
	for _, s := range in.Symbols {
		code, err := normalizeSymbol(s)
		if err != nil {
			return tool.Result{}, err
		}
		// A code of no known market has no A-share quote; like a code
		// missing from the market snapshot, it is left out.
		sym, err := stockSymbol(code)
		if err != nil || slices.Contains(syms, sym) {
			continue
		}
		syms = append(syms, sym)
	}
	var quotes map[string]record
	if len(syms) > 0 {
		// Any order of one set of codes shares a cache entry.
		sorted := slices.SortedFunc(slices.Values(syms), func(a, b symbol) int {
			return strings.Compare(a.tencent(), b.tencent())
		})
		key := make([]string, len(sorted))
		for i, s := range sorted {
			key[i] = s.tencent()
		}
		var err error
		quotes, err = cached(ctx, "quote:"+strings.Join(key, ","), quoteTTL, func(ctx context.Context) (map[string]record, error) {
			return fetchSpot(ctx, sorted, quoteColumns)
		})
		if err != nil {
			return tool.Result{}, err
		}
	}
	out := make([]record, 0, len(syms))
	for _, s := range syms {
		if r, ok := quotes[s.code]; ok {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return tool.Result{}, fmt.Errorf("no quotes returned for %q; codes may be invalid or market is closed", in.Symbols)
	}
	return jsonResult(out)
})
