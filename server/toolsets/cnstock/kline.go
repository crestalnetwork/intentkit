package cnstock

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/crestalnetwork/intentkit/server/tool"
)

// klineTTL shares K-line histories: past bars do not change and today's
// moves slowly enough for an agent.
const klineTTL = 15 * time.Minute

// klineColumns name the values of a kline line, East Money's f51-f61.
var klineColumns = []lineColumn{
	{"日期", 0}, {"开盘", 1}, {"收盘", 2}, {"最高", 3}, {"最低", 4}, {"成交量", 5},
	{"成交额", 6}, {"振幅", 7}, {"涨跌幅", 8}, {"涨跌额", 9}, {"换手率", 10},
}

// klinePeriod is a bar period on both sources.
type klinePeriod struct {
	em, tc string
	// perDay bounds the bars per calendar day from above.
	perDay float64
	// windows are the history lengths fetched (days): a call loads the
	// smallest that covers it and keeps its own range, so calls with
	// different days_back share an upstream request. Each but the last
	// fits one Tencent page.
	windows []int
}

var (
	klinePeriods = map[string]klinePeriod{
		"daily":   {"101", "day", 5.0 / 7, []int{890, 1825}},
		"weekly":  {"102", "week", 1.0 / 7, []int{1825}},
		"monthly": {"103", "month", 1.0 / 28, []int{1825}},
	}
	// klineAdjusts maps the adjustment to East Money's fqt; Tencent takes
	// the name itself.
	klineAdjusts = map[string]string{"": "0", "qfq": "1", "hfq": "2"}
)

type klineInput struct {
	Symbol   string  `json:"symbol" description:"6-digit A-share code, e.g. '600519'."`
	Period   string  `json:"period,omitempty" enum:"daily,weekly,monthly" description:"K-line period: daily / weekly / monthly."`
	DaysBack int     `json:"days_back,omitempty" description:"Number of calendar days of history to load (1-1825)."`
	Adjust   *string `json:"adjust,omitempty" enum:",qfq,hfq" description:"Price adjustment: '' raw, 'qfq' forward-adjusted, 'hfq' back-adjusted."`
}

var getKLine = newTool(tool.Spec{
	Name:  "cn_stock_get_kline",
	Title: "Get K-Line",
	Description: "Get historical K-line bars (open/high/low/close/volume) for a single A-share. " +
		"Forward-adjusted (qfq) by default. Use for trend, volatility and pattern analysis.",
}, func(ctx context.Context, in klineInput) (tool.Result, error) {
	code, err := normalizeSymbol(in.Symbol)
	if err != nil {
		return tool.Result{}, err
	}
	period := cmp.Or(in.Period, "daily")
	p, err := lookupArg("period", period, klinePeriods)
	if err != nil {
		return tool.Result{}, err
	}
	daysBack, err := intArg("days_back", in.DaysBack, 90, 1, 1825)
	if err != nil {
		return tool.Result{}, err
	}
	adjust := "qfq"
	if in.Adjust != nil {
		adjust = *in.Adjust // "" is raw prices
	}
	if _, err := lookupArg("adjust", adjust, klineAdjusts); err != nil {
		return tool.Result{}, err
	}
	sym, err := stockSymbol(code)
	if err != nil {
		return tool.Result{}, err
	}
	end := todayCN()
	start := end.AddDate(0, 0, -daysBack)
	window := daysBack
	if i := slices.IndexFunc(p.windows, func(w int) bool { return w >= daysBack }); i >= 0 {
		window = p.windows[i]
	}
	key := strings.Join([]string{"kline", code, period, adjust, strconv.Itoa(window), end.Format("20060102")}, ":")
	lines, err := cached(ctx, key, klineTTL, func(ctx context.Context) ([]string, error) {
		return fetchKlines(ctx, sym, p, adjust, end.AddDate(0, 0, -window), end)
	})
	if err != nil {
		return tool.Result{}, err
	}
	// Lines run oldest first and open with their date.
	first := start.Format(time.DateOnly)
	lines = lines[sort.SearchStrings(lines, first):]
	if len(lines) == 0 {
		return tool.Result{}, fmt.Errorf("no K-line data for %s between %s and %s; symbol may be delisted",
			code, first, end.Format(time.DateOnly))
	}
	rows := make([]record, len(lines))
	for i, line := range lines {
		rows[i] = slices.Insert(lineRecord(line, klineColumns), 1, field{"股票代码", code})
	}
	return jsonResult(rows)
})

// fetchKlines reads the bars of a security from beg to end as East Money
// kline lines ("date,open,close,high,low,volume,amount,amplitude,change%,
// change,turnover"): from Tencent, or from East Money when Tencent fails.
// It is empty when the security is unknown.
func fetchKlines(ctx context.Context, sym symbol, p klinePeriod, adjust string, beg, end time.Time) ([]string, error) {
	return withFallback("k-line data",
		func() ([]string, error) { return fetchTencentKlines(ctx, sym.tencent(), p, adjust, beg, end) },
		func() ([]string, error) { return fetchEMKlines(ctx, sym.secid(), p, adjust, beg, end) })
}

// fetchEMKlines reads East Money's kline lines from beg to end.
func fetchEMKlines(ctx context.Context, secid string, p klinePeriod, adjust string, beg, end time.Time) ([]string, error) {
	q := url.Values{
		"secid":   {secid},
		"ut":      {emKlineToken},
		"fields1": {"f1,f2,f3,f4,f5,f6"},
		"fields2": {"f51,f52,f53,f54,f55,f56,f57,f58,f59,f60,f61"},
		"klt":     {p.em},
		"fqt":     {klineAdjusts[adjust]},
		"beg":     {beg.Format("20060102")},
		"end":     {end.Format("20060102")},
	}
	return fetchLines(ctx, emHistoryURL+"/api/qt/stock/kline/get", q)
}

// tcMaxBars is the most bars Tencent returns per request.
const tcMaxBars = 640

// fetchTencentKlines reads Tencent's bars from beg to end. Tencent returns
// the last count bars up to a date and ignores the start, so pages go back
// from end until they pass beg. A Tencent bar is [date, open, close, high,
// low, volume (lots), {}, turnover %, amount (10k yuan), ...]; the changes
// and amplitude East Money adds are derived from the previous close.
func fetchTencentKlines(ctx context.Context, sym string, p klinePeriod, adjust string, beg, end time.Time) ([]string, error) {
	need := int(end.Sub(beg).Hours()/24*p.perDay) + 2
	var bars [][]json.RawMessage
	var prevClose string // the close before the first bar
	for to := end; len(bars) < need; {
		count := min(tcMaxBars, need-len(bars))
		page, prec, err := fetchTencentKlinePage(ctx, sym, p.tc, adjust, beg, to, count)
		if err != nil {
			return nil, err
		}
		bars, prevClose = append(page, bars...), prec
		if len(page) < count {
			break
		}
		first, err := parseDate(cell(page[0], 0))
		if err != nil || !first.After(beg) {
			break
		}
		to = first.AddDate(0, 0, -1)
	}
	first := beg.Format(time.DateOnly)
	lines := make([]string, 0, len(bars))
	for _, b := range bars {
		date, last := cell(b, 0), cell(b, 2)
		chg, pct, amp := changes(last, cell(b, 3), cell(b, 4), prevClose)
		prevClose = last
		if date < first {
			continue
		}
		lines = append(lines, strings.Join([]string{
			date, cell(b, 1), last, cell(b, 3), cell(b, 4),
			scaledText(cell(b, 5), 0), scaledText(cell(b, 8), 4), amp, pct, chg, cell(b, 7),
		}, ","))
	}
	return lines, nil
}

// fetchTencentKlinePage reads the last count bars up to a date, and the
// close before them.
func fetchTencentKlinePage(ctx context.Context, sym, period, adjust string, beg, to time.Time, count int) ([][]json.RawMessage, string, error) {
	param := strings.Join([]string{
		sym, period, beg.Format(time.DateOnly), to.Format(time.DateOnly), strconv.Itoa(count), adjust,
	}, ",")
	var resp struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := fetchJSON(ctx, tcKlineURL+"/appstock/app/newfqkline/get", url.Values{"param": {param}}, &resp); err != nil {
		return nil, "", err
	}
	var data map[string]map[string]json.RawMessage
	if resp.Code != 0 || resp.Msg != "" || json.Unmarshal(resp.Data, &data) != nil || data[sym] == nil {
		return nil, "", fmt.Errorf("unexpected Tencent K-line response (code %d, %q)", resp.Code, resp.Msg)
	}
	sec := data[sym]
	var rows [][]json.RawMessage
	if raw := sec[adjust+period]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, "", fmt.Errorf("decode Tencent K-lines: %w", err)
		}
	} else if adjust != "" && len(sec[period]) > len("[]") {
		// Raw prices only, for a security Tencent does not adjust.
		return nil, "", fmt.Errorf("no %s prices from Tencent", adjust)
	}
	// Unknown codes get an empty (plain) series.
	return rows, rawString(sec["prec"]), nil
}

// cell returns a bar value as text ("" when missing).
func cell(bar []json.RawMessage, i int) string {
	if i < len(bar) {
		return rawString(bar[i])
	}
	return ""
}

// changes derives a bar's change, change % and amplitude % from the
// previous close, rounded to 2 places as East Money reports them; "" when
// a value is missing.
func changes(last, high, low, prev string) (chg, pct, amp string) {
	c, err1 := decimal.NewFromString(last)
	p, err2 := decimal.NewFromString(prev)
	if err1 != nil || err2 != nil || p.IsZero() {
		return "", "", ""
	}
	d := c.Sub(p)
	chg, pct = d.StringFixed(2), d.Div(p).Shift(2).StringFixed(2)
	h, err1 := decimal.NewFromString(high)
	l, err2 := decimal.NewFromString(low)
	if err1 == nil && err2 == nil {
		amp = h.Sub(l).Div(p).Shift(2).StringFixed(2)
	}
	return chg, pct, amp
}
