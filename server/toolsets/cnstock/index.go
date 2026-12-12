package cnstock

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// marketIndex is an index the tool accepts by name.
type marketIndex struct {
	name string
	sym  symbol
}

// The headline indices of Shanghai and Shenzhen, which also frame the
// market capital flow.
var (
	shComposite = symbol{"sh", "000001"}
	szComponent = symbol{"sz", "399001"}
)

// marketIndices are the accepted indices, in the order the description
// lists them.
var marketIndices = []marketIndex{
	{"上证指数", shComposite},
	{"沪深300", symbol{"sh", "000300"}},
	{"中证500", symbol{"sh", "000905"}},
	{"中证1000", symbol{"sh", "000852"}},
	{"深证成指", szComponent},
	{"创业板指", symbol{"sz", "399006"}},
	{"科创50", symbol{"sh", "000688"}},
}

var defaultIndices = []string{"上证指数", "深证成指", "创业板指", "沪深300"}

const (
	indexSpotTTL    = 30 * time.Second
	indexHistoryTTL = 30 * time.Minute
	// History covers 45 calendar days to yield 30 trading days.
	indexHistoryDays = 45
	indexHistoryBars = 30
)

// indexColumns are the columns of akshare's index spot table (bar its row
// number), with their East Money fields.
var indexColumns = append(slices.Clone(spotColumns), column{"量比", "f10", 49, asNumber})

type indexInput struct {
	Indices []string `json:"indices,omitempty" description:"Index names. Allowed: 上证指数, 沪深300, 中证500, 中证1000, 深证成指, 创业板指, 科创50. Defaults to the four headline indices."`
	History string   `json:"history,omitempty" enum:"spot,30d" description:"'spot' returns latest snapshot only; '30d' adds 30 daily bars."`
}

type indexResult struct {
	Spot    []record `json:"spot"`
	History record   `json:"history,omitempty"`
}

var getIndex = newTool(tool.Spec{
	Name:  "cn_stock_get_index",
	Title: "Get Index",
	Description: "Get spot value (and optional 30-day history) for major Chinese stock indices " +
		"such as 上证指数, 深证成指, 创业板指, 沪深300. Use to gauge overall market direction.",
}, func(ctx context.Context, in indexInput) (tool.Result, error) {
	names := in.Indices
	if names == nil {
		names = defaultIndices
	}
	indices := make([]*marketIndex, len(names))
	var unknown []string
	for i, n := range names {
		j := slices.IndexFunc(marketIndices, func(ix marketIndex) bool { return ix.name == n })
		if j < 0 {
			unknown = append(unknown, n)
			continue
		}
		indices[i] = &marketIndices[j]
	}
	if len(unknown) > 0 {
		allowed := make([]string, len(marketIndices))
		for i, ix := range marketIndices {
			allowed[i] = ix.name
		}
		return tool.Result{}, fmt.Errorf("unknown index names: %q. Allowed: %q", unknown, allowed)
	}
	history, err := enumArg("history", cmp.Or(in.History, "spot"), "spot", "30d")
	if err != nil {
		return tool.Result{}, err
	}

	// The spot snapshot and the histories load concurrently.
	var (
		res     = indexResult{Spot: []record{}}
		histErr error
		wg      sync.WaitGroup
	)
	if history == "30d" {
		wg.Go(func() { res.History, histErr = indexHistories(ctx, indices) })
	}
	spot, err := cached(ctx, "index_spot", indexSpotTTL, fetchIndexSpot)
	wg.Wait()
	if err != nil {
		return tool.Result{}, err
	}
	if histErr != nil {
		return tool.Result{}, histErr
	}
	for _, ix := range indices {
		if r, ok := spot[ix.sym.code]; ok {
			res.Spot = append(res.Spot, r)
		}
	}
	return jsonResult(res)
})

// fetchIndexSpot reads the latest values of every accepted index, by code.
func fetchIndexSpot(ctx context.Context) (map[string]record, error) {
	syms := make([]symbol, len(marketIndices))
	for i, ix := range marketIndices {
		syms[i] = ix.sym
	}
	return fetchSpot(ctx, syms, indexColumns)
}

// indexHistories loads the last 30 daily bars of each index concurrently,
// keyed by name in request order.
func indexHistories(ctx context.Context, indices []*marketIndex) (record, error) {
	var unique []*marketIndex
	for _, ix := range indices {
		if !slices.Contains(unique, ix) {
			unique = append(unique, ix)
		}
	}
	end := todayCN()
	beg := end.AddDate(0, 0, -indexHistoryDays)
	bars := make([][]string, len(unique))
	errs := make([]error, len(unique))
	var wg sync.WaitGroup
	for i, ix := range unique {
		wg.Go(func() {
			key := strings.Join([]string{"index_hist", ix.sym.code, beg.Format("20060102"), end.Format("20060102")}, ":")
			bars[i], errs[i] = cached(ctx, key, indexHistoryTTL, func(ctx context.Context) ([]string, error) {
				return fetchKlines(ctx, ix.sym, klinePeriods["daily"], "", beg, end)
			})
		})
	}
	wg.Wait()
	out := make(record, len(unique))
	for i, ix := range unique {
		if errs[i] != nil {
			return nil, errs[i]
		}
		out[i] = field{ix.name, lineRecords(bars[i][max(0, len(bars[i])-indexHistoryBars):], klineColumns)}
	}
	return out, nil
}
