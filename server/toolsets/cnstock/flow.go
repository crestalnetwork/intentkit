package cnstock

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

const (
	flowTTL     = 5 * time.Minute
	maxFlowDays = 30
)

// A fund-flow line holds: date, net inflow of main/small/medium/large/
// extra-large orders, the same as shares of turnover, then two prices with
// their changes (the stock, or the Shanghai and Shenzhen indices).
var (
	flowShares = []lineColumn{
		{"主力净流入-净额", 1}, {"主力净流入-净占比", 6},
		{"超大单净流入-净额", 5}, {"超大单净流入-净占比", 10},
		{"大单净流入-净额", 4}, {"大单净流入-净占比", 9},
		{"中单净流入-净额", 3}, {"中单净流入-净占比", 8},
		{"小单净流入-净额", 2}, {"小单净流入-净占比", 7},
	}
	stockFlowColumns  = append([]lineColumn{{"日期", 0}, {"收盘价", 11}, {"涨跌幅", 12}}, flowShares...)
	marketFlowColumns = append([]lineColumn{
		{"日期", 0}, {"上证-收盘价", 11}, {"上证-涨跌幅", 12}, {"深证-收盘价", 13}, {"深证-涨跌幅", 14},
	}, flowShares...)
)

type flowInput struct {
	Scope  string `json:"scope" enum:"stock,market" description:"'stock' for individual flow (requires symbol); 'market' for whole-market flow."`
	Symbol string `json:"symbol,omitempty" description:"6-digit A-share code; required when scope='stock'."`
	Days   int    `json:"days,omitempty" description:"Number of recent trading days to return (1-30)."`
}

var getCapitalFlow = newTool(tool.Spec{
	Name:  "cn_stock_get_capital_flow",
	Title: "Get Capital Flow",
	Description: "Get net capital inflow / outflow data. For an individual stock returns recent " +
		"main / retail / institutional flows; for the whole market returns aggregate " +
		"north-bound and main-fund flows. Use to gauge smart-money positioning.",
}, func(ctx context.Context, in flowInput) (tool.Result, error) {
	scope, err := enumArg("scope", in.Scope, "stock", "market")
	if err != nil {
		return tool.Result{}, err
	}
	days, err := intArg("days", in.Days, 5, 1, maxFlowDays)
	if err != nil {
		return tool.Result{}, err
	}
	key, subject := "flow:market", "the market"
	q := url.Values{"secid": {shComposite.secid()}, "secid2": {szComponent.secid()}}
	cols := marketFlowColumns
	if scope == "stock" {
		code, err := stockArg(in.Symbol)
		if err != nil {
			return tool.Result{}, err
		}
		sym, err := stockSymbol(code)
		if err != nil {
			return tool.Result{}, err
		}
		key, subject = "flow:stock:"+code, code
		q = url.Values{"secid": {sym.secid()}}
		cols = stockFlowColumns
	}
	lines, err := cached(ctx, key, flowTTL, func(ctx context.Context) ([]string, error) {
		return fetchFlow(ctx, q)
	})
	if err != nil {
		return tool.Result{}, err
	}
	if len(lines) == 0 {
		return tool.Result{}, fmt.Errorf("no capital flow data for %s", subject)
	}
	return jsonResult(lineRecords(lines[max(0, len(lines)-days):], cols))
})

// fetchFlow reads the last maxFlowDays daily fund-flow lines of the
// securities in q; nil when they are unknown.
func fetchFlow(ctx context.Context, q url.Values) ([]string, error) {
	q.Set("lmt", strconv.Itoa(maxFlowDays))
	q.Set("klt", "101")
	q.Set("fields1", "f1,f2,f3,f7")
	q.Set("fields2", "f51,f52,f53,f54,f55,f56,f57,f58,f59,f60,f61,f62,f63,f64,f65")
	q.Set("ut", emFlowToken)
	return fetchLines(ctx, emHistoryURL+"/api/qt/stock/fflow/daykline/get", q)
}
