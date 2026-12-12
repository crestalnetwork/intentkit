package cnstock

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

const (
	financialsTTL = 6 * time.Hour
	maxPeriods    = 40
)

// financialsTables maps the reporting cadence to its table in 10jqka's
// finance page.
var financialsTables = map[string]string{
	"按报告期": "report",
	"按年度":  "year",
	"按单季度": "simple",
}

type financialsInput struct {
	Symbol    string `json:"symbol" description:"6-digit A-share code, e.g. '600519'."`
	Indicator string `json:"indicator,omitempty" enum:"按报告期,按年度,按单季度" description:"Reporting cadence to fetch."`
	Limit     int    `json:"limit,omitempty" description:"Maximum number of recent reporting periods to return (1-40)."`
}

var getFinancials = newTool(tool.Spec{
	Name:  "cn_stock_get_financials",
	Title: "Get Financials",
	Description: "Get key financial metrics (EPS, ROE, profit, revenue, margins, growth) for " +
		"an A-share by reporting period. Use for fundamental analysis and trend tracking.",
}, func(ctx context.Context, in financialsInput) (tool.Result, error) {
	code, err := normalizeSymbol(in.Symbol)
	if err != nil {
		return tool.Result{}, err
	}
	table, err := lookupArg("indicator", cmp.Or(in.Indicator, "按报告期"), financialsTables)
	if err != nil {
		return tool.Result{}, err
	}
	limit, err := intArg("limit", in.Limit, 8, 1, maxPeriods)
	if err != nil {
		return tool.Result{}, err
	}
	// One page holds every cadence, so it is fetched once per stock.
	tables, err := cached(ctx, "financials:"+code, financialsTTL, func(ctx context.Context) (map[string][]record, error) {
		return fetchFinancials(ctx, code)
	})
	if err != nil {
		return tool.Result{}, err
	}
	rows := tables[table]
	if len(rows) == 0 {
		return tool.Result{}, fmt.Errorf("no financials returned for %s", code)
	}
	// Rows run oldest first; the most recent periods are kept.
	return jsonResult(rows[max(0, len(rows)-limit):])
})

// fetchFinancials reads 10jqka's finance page of a stock: per table
// (report, year, simple) a row per reporting period, the latest maxPeriods
// oldest first, with "报告期" and one column per metric. The page embeds
// the data as JSON in <p id="main">: a title list naming the metrics, and
// per table a period row followed by a row per metric.
func fetchFinancials(ctx context.Context, code string) (map[string][]record, error) {
	body, err := fetch(ctx, thsURL+"/"+code+"/finance.html", nil, nil)
	if err != nil {
		return nil, err
	}
	const open = `<p id="main">`
	start := bytes.Index(body, []byte(open))
	if start < 0 {
		// Unknown codes get a page without data, as would a new layout.
		return nil, fmt.Errorf("no financial data on 10jqka's page for %s", code)
	}
	body = body[start+len(open):]
	if end := bytes.Index(body, []byte("</p>")); end >= 0 {
		body = body[:end]
	}
	var page struct {
		Title  []any
		Report [][]any
		Year   [][]any
		Simple [][]any
	}
	dec := json.NewDecoder(strings.NewReader(html.UnescapeString(string(body))))
	dec.UseNumber()
	if err := dec.Decode(&page); err != nil {
		return nil, fmt.Errorf("decode financials page: %w", err)
	}
	// A title is a name or [name, unit, ...]; the first heads the period row.
	var metrics []string
	for _, t := range page.Title[min(1, len(page.Title)):] {
		if named, ok := t.([]any); ok && len(named) > 0 {
			t = named[0]
		}
		metrics = append(metrics, fmt.Sprint(t))
	}
	return map[string][]record{
		"report": financialsTable(page.Report, metrics),
		"year":   financialsTable(page.Year, metrics),
		"simple": financialsTable(page.Simple, metrics),
	}, nil
}

// financialsTable transposes a page table (a period row, then a row per
// metric) into the latest maxPeriods period records, oldest first.
func financialsTable(data [][]any, metrics []string) []record {
	if len(data) == 0 {
		return nil
	}
	periods, values := data[0], data[1:]
	rows := make([]record, len(periods))
	for j, period := range periods {
		r := make(record, 0, len(metrics)+1)
		r = append(r, field{"报告期", period})
		for i, name := range metrics {
			var v any
			if i < len(values) && j < len(values[i]) {
				v = values[i][j]
			}
			r = append(r, field{name, v})
		}
		rows[j] = r
	}
	// Periods come newest first; dates (or years) sort by their text.
	slices.SortStableFunc(rows, func(a, b record) int {
		return strings.Compare(fmt.Sprint(a[0].val), fmt.Sprint(b[0].val))
	})
	return slices.Clone(rows[max(0, len(rows)-maxPeriods):]) // drop older periods
}
