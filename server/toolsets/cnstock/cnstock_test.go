package cnstock

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

// upstream is a fake of every cn_stock upstream (their paths do not
// overlap), recording each request.
type upstream struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (u *upstream) hits(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, r := range u.reqs {
		if r.URL.Path == path {
			n++
		}
	}
	return n
}

// last returns the latest request to path.
func (u *upstream) last(path string) *http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := len(u.reqs) - 1; i >= 0; i-- {
		if u.reqs[i].URL.Path == path {
			return u.reqs[i]
		}
	}
	return nil
}

// body serves a fixed response.
func body(s string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(s)) }
}

// fixedNow is 2026-10-10 18:00 UTC: already 2026-10-11 in Shanghai.
var fixedNow = time.Date(2026, 10, 10, 18, 0, 0, 0, time.UTC)

func setup(t *testing.T, routes map[string]http.HandlerFunc) (*upstream, context.Context) {
	t.Helper()
	up := &upstream{}
	mux := http.NewServeMux()
	for pattern, h := range routes {
		mux.HandleFunc(pattern, h)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.mu.Lock()
		up.reqs = append(up.reqs, r.Clone(context.Background()))
		up.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	bases := []*string{&tcQuoteURL, &tcKlineURL, &emQuoteURL, &emHistoryURL, &emSearchURL, &emFastNewsURL, &emNoticeURL, &thsURL, &szseURL}
	old := make([]string, len(bases))
	for i, b := range bases {
		old[i], *b = *b, srv.URL
	}
	shared, now = newResponseCache(), func() time.Time { return fixedNow }
	t.Cleanup(func() {
		for i, b := range bases {
			*b = old[i]
		}
		shared, now = newResponseCache(), time.Now
	})
	return up, tooltest.Context(tooltest.Env(t))
}

// call runs a tool that must succeed and returns its text.
func call(t *testing.T, ctx context.Context, tl *tool.Tool, in any) string {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	require.False(t, isErr, text)
	return text
}

// callErr runs a tool that must fail and returns its error text.
func callErr(t *testing.T, ctx context.Context, tl *tool.Tool, in any) string {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	require.True(t, isErr, text)
	return text
}

func decode[T any](t *testing.T, text string) T {
	t.Helper()
	var out T
	require.NoError(t, json.Unmarshal([]byte(text), &out), text)
	return out
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("cn_stock")
	require.True(t, ok)
	assert.Equal(t, "China A-Share", ts.Title)
	assert.NotContains(t, ts.Description, "akshare")
	assert.Equal(t, []string{"Analytics", "Stocks", "China"}, ts.Tags)
	assert.Equal(t, "cn_stock.svg", ts.Icon)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.Web3)
	assert.Nil(t, ts.Available)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.True(t, tl.Parallel, tl.Name)
		assert.False(t, tl.TeamOnly, tl.Name)
		assert.True(t, tl.Price.Equal(tool.DefaultPrice), tl.Name)
		assert.Contains(t, tl.Info().Required, tool.DisplayMessageArg, tl.Name)
	}
	assert.Equal(t, []string{
		"cn_stock_get_quote", "cn_stock_get_kline", "cn_stock_get_index", "cn_stock_get_board",
		"cn_stock_get_capital_flow", "cn_stock_get_news", "cn_stock_get_announcement",
		"cn_stock_get_financials", "cn_stock_is_trading_day",
	}, names)

	required := map[*tool.Tool][]string{
		getQuote: {"symbols"}, getKLine: {"symbol"}, getIndex: nil, getBoard: nil,
		getCapitalFlow: {"scope"}, getNews: {"scope"}, getAnnouncement: nil,
		getFinancials: {"symbol"}, isTradingDay: nil,
	}
	for tl, want := range required {
		assert.ElementsMatch(t, append(want, tool.DisplayMessageArg), tl.Info().Required, tl.Name)
	}
	// Enum tags list exactly the values the lookup tables accept.
	for tl, tables := range map[*tool.Tool]map[string][]string{
		getKLine: {
			"period": slices.Collect(maps.Keys(klinePeriods)),
			"adjust": slices.Collect(maps.Keys(klineAdjusts)),
		},
		getBoard:      {"kind": slices.Collect(maps.Keys(boardFilters))},
		getFinancials: {"indicator": slices.Collect(maps.Keys(financialsTables))},
	} {
		for arg, keys := range tables {
			assert.ElementsMatch(t, keys, tl.Info().Parameters[arg].(map[string]any)["enum"], arg)
		}
	}

	// The index description lists exactly the accepted names.
	var allowed []string
	for _, ix := range marketIndices {
		allowed = append(allowed, ix.name)
	}
	indices := getIndex.Info().Parameters["indices"].(map[string]any)
	assert.Contains(t, indices["description"], "Allowed: "+strings.Join(allowed, ", ")+".")
}

func TestNormalizeSymbol(t *testing.T) {
	for in, want := range map[string]string{
		"600519": "600519", "sh600519": "600519", "SH600519": "600519",
		"600519.SH": "600519", " 600519.sh ": "600519", "bj920002": "920002",
	} {
		got, err := normalizeSymbol(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"60051", "abcdef", "sh60051x", "", "6005190"} {
		_, err := normalizeSymbol(in)
		assert.ErrorContains(t, err, "invalid A-share code", in)
	}
	for code, want := range map[string][2]string{
		"600519": {"sh600519", "1.600519"}, "688981": {"sh688981", "1.688981"},
		"000001": {"sz000001", "0.000001"}, "300750": {"sz300750", "0.300750"},
		"920002": {"bj920002", "0.920002"}, "830799": {"bj830799", "0.830799"}, "430047": {"bj430047", "0.430047"},
	} {
		got, err := stockSymbol(code)
		require.NoError(t, err, code)
		assert.Equal(t, want, [2]string{got.tencent(), got.secid()}, code)
	}
	_, err := stockSymbol("900901")
	assert.ErrorContains(t, err, "cannot infer market")
}

func TestNumber(t *testing.T) {
	assert.Equal(t, json.Number("1263.00"), number("1263.00"))
	assert.Equal(t, json.Number("-0.19"), number(" -0.19 "))
	assert.Equal(t, 1.0, number("01"))
	for _, s := range []string{"-", "", "NaN", "Inf", "abc"} {
		assert.Nil(t, number(s), s)
	}
	assert.Nil(t, rawNumber(json.RawMessage(`"-"`)))
	assert.Nil(t, rawNumber(nil))
	assert.Equal(t, json.Number("1263.0"), rawNumber(json.RawMessage(`1263.0`)))
	assert.Equal(t, "600519", rawString(json.RawMessage(`"600519"`)))
	assert.Empty(t, rawString(json.RawMessage(`null`)))
}

func TestParseDate(t *testing.T) {
	for _, s := range []string{"2026-10-09", "20261009", "2026/10/09", " 2026-10-09 "} {
		d, err := parseDate(s)
		require.NoError(t, err, s)
		assert.Equal(t, "2026-10-09", d.Format(time.DateOnly))
	}
	_, err := parseDate("10/09/2026")
	assert.ErrorContains(t, err, "cannot parse date")
}

const quoteFixture = `{"rc":0,"data":{"total":3,"diff":[
 {"f2":11.59,"f3":-1.61,"f4":-0.19,"f5":1078106,"f6":1259717108.28,"f7":2.63,"f8":0.56,"f9":4.38,"f12":"000001","f13":0,"f14":"平安银行","f15":11.89,"f16":11.58,"f17":11.78,"f18":11.78,"f20":224914591915,"f21":224911889046,"f23":0.49},
 {"f2":1263.0,"f3":0.57,"f4":7.21,"f5":35111,"f6":4453223189.0,"f7":2.12,"f8":0.28,"f9":17.73,"f12":"600519","f13":1,"f14":"贵州茅台","f15":1282.0,"f16":1255.42,"f17":1255.42,"f18":1255.79,"f20":1578853062063,"f21":1578853062063,"f23":6.28},
 {"f2":"-","f3":"-","f4":"-","f5":"-","f6":"-","f7":"-","f8":0.0,"f9":"-","f12":"830799","f13":0,"f14":"艾融软件","f15":"-","f16":"-","f17":"-","f18":34.28,"f20":"-","f21":"-","f23":"-"}]}}`

// The East Money tests below run the fallback: the fake has no Tencent
// routes, so Tencent answers 404.

func TestGetQuoteFallback(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{"/api/qt/ulist.np/get": body(quoteFixture)})
	in := map[string]any{"symbols": []string{"sh600519", "000001.SZ", "600519", "900901", "830799"}}
	text := call(t, ctx, getQuote, in)
	// Columns keep the Python order; rows follow the request.
	assert.True(t, strings.HasPrefix(text, `[{"代码":"600519","名称":"贵州茅台","最新价":1263.0,"涨跌幅":0.57,"涨跌额":7.21,`+
		`"成交量":35111,"成交额":4453223189.0,"振幅":2.12,"最高":1282.0,"最低":1255.42,"今开":1255.42,"昨收":1255.79,`+
		`"换手率":0.28,"市盈率-动态":17.73,"市净率":6.28,"总市值":1578853062063,"流通市值":1578853062063},`), text)
	rows := decode[[]map[string]any](t, text)
	require.Len(t, rows, 3)
	assert.Equal(t, "000001", rows[1]["代码"])
	assert.Equal(t, "830799", rows[2]["代码"])
	assert.Nil(t, rows[2]["最新价"], "placeholders become null")
	assert.Contains(t, rows[2], "最新价")

	q := up.last("/api/qt/ulist.np/get").URL.Query()
	// 900901 has no A-share market and the duplicate is dropped; the
	// order is the cache key's (bj, sh, sz).
	assert.Equal(t, "0.830799,1.600519,0.000001", q.Get("secids"))
	assert.Equal(t, "2", q.Get("fltt"))
	assert.Equal(t, "f12,f14,f2,f3,f4,f5,f6,f7,f15,f16,f17,f18,f8,f9,f23,f20,f21", q.Get("fields"))
	assert.Contains(t, up.last("/api/qt/ulist.np/get").Header.Get("User-Agent"), "Mozilla/5.0")

	// The same set of codes, in any order, is served from the cache.
	call(t, ctx, getQuote, map[string]any{"symbols": []string{"830799", "000001", "600519"}})
	assert.Equal(t, 1, up.hits("/api/qt/ulist.np/get"))
}

func TestGetQuoteErrors(t *testing.T) {
	_, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/ulist.np/get": body(`{"rc":0,"data":null}`),
	})
	assert.Contains(t, callErr(t, ctx, getQuote, map[string]any{"symbols": []string{}}), "validation error")
	many := make([]string, 51)
	for i := range many {
		many[i] = "600519"
	}
	assert.Contains(t, callErr(t, ctx, getQuote, map[string]any{"symbols": many}), "validation error")
	assert.Contains(t, callErr(t, ctx, getQuote, map[string]any{"symbols": []string{"60051x"}}), "invalid A-share code")
	assert.Contains(t, callErr(t, ctx, getQuote, map[string]any{"symbols": []string{"600000"}}), "no quotes returned")
	assert.Contains(t, callErr(t, ctx, getQuote, map[string]any{"symbols": []string{"900901"}}), "no quotes returned")
}

func TestUpstreamErrorsAreNotCached(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/ulist.np/get": func(w http.ResponseWriter, _ *http.Request) {
			if fail.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(quoteFixture))
		},
	})
	in := map[string]any{"symbols": []string{"600519"}}
	assert.Contains(t, callErr(t, ctx, getQuote, in), "HTTP 502")
	fail.Store(false)
	call(t, ctx, getQuote, in)
	assert.Equal(t, 2, up.hits("/api/qt/ulist.np/get"))
}

func TestConcurrentMissesShareOneFetch(t *testing.T) {
	release := make(chan struct{})
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/ulist.np/get": func(w http.ResponseWriter, _ *http.Request) {
			<-release
			_, _ = w.Write([]byte(quoteFixture))
		},
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			text, isErr, err := tooltest.Call(ctx, getQuote, map[string]any{"symbols": []string{"600519"}})
			assert.NoError(t, err)
			assert.False(t, isErr, text)
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	assert.Equal(t, 1, up.hits("/api/qt/ulist.np/get"))
}

func TestCacheIsBounded(t *testing.T) {
	_, ctx := setup(t, nil)
	for i := range cacheSize + 10 {
		ttl := time.Duration(i+1) * time.Minute
		v, err := cached(ctx, strconv.Itoa(i), ttl, func(context.Context) (int, error) { return i, nil })
		require.NoError(t, err)
		assert.Equal(t, i, v)
	}
	assert.Len(t, shared.entries, cacheSize)
	assert.NotContains(t, shared.entries, "9", "the entries expiring soonest go first")
	assert.Contains(t, shared.entries, "10")
}

func klines(n int) string {
	lines := make([]string, n)
	for i := range lines {
		day := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, i).Format(time.DateOnly)
		lines[i] = `"` + day + `,10.00,10.50,11.00,9.80,1000,10500.00,12.00,5.00,0.50,1.20"`
	}
	return `{"rc":0,"data":{"code":"x","klines":[` + strings.Join(lines, ",") + `]}}`
}

func TestGetKLineFallback(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/stock/kline/get": body(`{"rc":0,"data":{"code":"600519","klines":[
			"2026-10-08,1252.90,1255.79,1258.00,1242.00,25168,3145413157.00,1.27,-0.22,-2.83,0.20",
			"2026-10-09,1255.42,1263.00,1282.00,1255.42,35111,4453223189.00,2.12,0.57,7.21,0.28"]}}`),
	})
	text := call(t, ctx, getKLine, map[string]any{"symbol": "600519", "period": "weekly", "adjust": "hfq"})
	assert.True(t, strings.HasPrefix(text, `[{"日期":"2026-10-08","股票代码":"600519","开盘":1252.90,"收盘":1255.79,`+
		`"最高":1258.00,"最低":1242.00,"成交量":25168,"成交额":3145413157.00,"振幅":1.27,"涨跌幅":-0.22,"涨跌额":-2.83,"换手率":0.20},`), text)
	assert.Len(t, decode[[]map[string]any](t, text), 2)
	q := up.last("/api/qt/stock/kline/get").URL.Query()
	assert.Equal(t, "1.600519", q.Get("secid"))
	assert.Equal(t, "102", q.Get("klt"))
	assert.Equal(t, "2", q.Get("fqt"))
	// Weekly bars come in one 5-year window (today in Shanghai is 2026-10-11).
	assert.Equal(t, "20211012", q.Get("beg"))
	assert.Equal(t, "20261011", q.Get("end"))

	call(t, ctx, getKLine, map[string]any{"symbol": "000001", "adjust": ""})
	q = up.last("/api/qt/stock/kline/get").URL.Query()
	assert.Equal(t, "0.000001", q.Get("secid"))
	assert.Equal(t, "101", q.Get("klt"))
	assert.Equal(t, "0", q.Get("fqt"), "an explicit empty adjust is raw prices")

	call(t, ctx, getKLine, map[string]any{"symbol": "000001", "days_back": 1000})
	q = up.last("/api/qt/stock/kline/get").URL.Query()
	assert.Equal(t, "1", q.Get("fqt"), "qfq by default")
	assert.Equal(t, "20211012", q.Get("beg"), "the 1825-day window")

	assert.Contains(t, callErr(t, ctx, getKLine, map[string]any{"symbol": "600519", "days_back": 1826}), "validation error")
	assert.Contains(t, callErr(t, ctx, getKLine, map[string]any{"symbol": "600519", "period": "hourly"}), "validation error")
	assert.Contains(t, callErr(t, ctx, getKLine, map[string]any{"symbol": "600519", "adjust": "x"}), "validation error")
}

func TestGetKLineWindows(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/stock/kline/get": body(`{"rc":0,"data":{"code":"600519","klines":[
			"2026-07-20,1,1,1,1,1,1,1,1,1,1",
			"2026-10-05,2,2,2,2,2,2,2,2,2,2",
			"2026-10-06,3,3,3,3,3,3,3,3,3,3",
			"2026-10-09,4,4,4,4,4,4,4,4,4,4"]}}`),
	})
	rows := decode[[]map[string]any](t, call(t, ctx, getKLine, map[string]any{"symbol": "600519", "days_back": 5}))
	require.Len(t, rows, 2, "bars before the requested range are dropped")
	assert.Equal(t, "2026-10-06", rows[0]["日期"])
	assert.Len(t, decode[[]any](t, call(t, ctx, getKLine, map[string]any{"symbol": "600519", "days_back": 400})), 4)
	assert.Equal(t, 1, up.hits("/api/qt/stock/kline/get"), "both ranges share the 890-day window")
	assert.Equal(t, "20240504", up.last("/api/qt/stock/kline/get").URL.Query().Get("beg"))
	assert.Contains(t, callErr(t, ctx, getKLine, map[string]any{"symbol": "600519", "days_back": 1}),
		"no K-line data for 600519 between 2026-10-10 and 2026-10-11")
}

func TestGetKLineEmpty(t *testing.T) {
	_, ctx := setup(t, map[string]http.HandlerFunc{"/api/qt/stock/kline/get": body(`{"rc":0,"data":null}`)})
	assert.Contains(t, callErr(t, ctx, getKLine, map[string]any{"symbol": "600519"}),
		"no K-line data for 600519 between 2026-07-13 and 2026-10-11")
}

const indexSpotFixture = `{"rc":0,"data":{"total":2,"diff":[
 {"f2":3813.79,"f3":0.05,"f4":1.89,"f5":535149921,"f6":888561198264.0,"f7":1.85,"f10":1.22,"f12":"000001","f13":1,"f14":"上证指数","f15":3824.71,"f16":3754.14,"f17":3804.09,"f18":3811.9},
 {"f2":12345.6,"f3":-0.4,"f4":-50.1,"f5":1,"f6":2,"f7":3,"f10":"-","f12":"399001","f13":0,"f14":"深证成指","f15":1,"f16":2,"f17":3,"f18":4}]}}`

func TestGetIndexFallback(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/ulist.np/get":    body(indexSpotFixture),
		"/api/qt/stock/kline/get": body(klines(35)),
	})
	text := call(t, ctx, getIndex, map[string]any{"indices": []string{"深证成指", "上证指数"}, "history": "30d"})
	out := decode[struct {
		Spot    []map[string]any            `json:"spot"`
		History map[string][]map[string]any `json:"history"`
	}](t, text)
	require.Len(t, out.Spot, 2)
	assert.Equal(t, "深证成指", out.Spot[0]["名称"])
	assert.Equal(t, "上证指数", out.Spot[1]["名称"])
	assert.Nil(t, out.Spot[0]["量比"])
	assert.True(t, strings.HasPrefix(text, `{"spot":[{"代码":"399001","名称":"深证成指","最新价":12345.6,`), text)
	// History keeps the requested order and the last 30 bars.
	assert.Less(t, strings.Index(text, `"深证成指":[{"日期"`), strings.Index(text, `"上证指数":[{"日期"`))
	require.Len(t, out.History["上证指数"], 30)
	assert.Equal(t, "2026-09-04", out.History["上证指数"][29]["日期"])
	assert.NotContains(t, out.History["上证指数"][0], "股票代码")

	q := up.last("/api/qt/ulist.np/get").URL.Query()
	assert.Equal(t, "1.000001,1.000300,1.000905,1.000852,0.399001,0.399006,1.000688", q.Get("secids"))
	assert.Equal(t, 2, up.hits("/api/qt/stock/kline/get"))
	kq := up.last("/api/qt/stock/kline/get").URL.Query()
	assert.Equal(t, "20260827", kq.Get("beg"))
	assert.Equal(t, "20261011", kq.Get("end"))
	assert.Equal(t, "0", kq.Get("fqt"))

	// Defaults: the four headline indices, spot only (missing ones skipped).
	text = call(t, ctx, getIndex, map[string]any{})
	assert.NotContains(t, text, "history")
	spot := decode[struct {
		Spot []map[string]any `json:"spot"`
	}](t, text).Spot
	require.Len(t, spot, 2)
	assert.Equal(t, "上证指数", spot[0]["名称"])
	assert.Equal(t, 1, up.hits("/api/qt/ulist.np/get"), "spot is cached")

	assert.Contains(t, callErr(t, ctx, getIndex, map[string]any{"indices": []string{"上证指数", "道琼斯"}}),
		`unknown index names: ["道琼斯"]`)
	assert.Contains(t, callErr(t, ctx, getIndex, map[string]any{"history": "1y"}), "validation error")
	assert.Equal(t, `{"spot":[]}`, call(t, ctx, getIndex, map[string]any{"indices": []string{}}))
}

// tencentQuotes is Tencent's answer for 600519, 000001 (both traded) and
// 830799 (not traded: zero open, high and low), plus an unknown code.
const tencentQuotes = `v_sh600519="1~贵州茅台~600519~1263.00~1255.79~1255.42~35111~19932~15179~1263.00~73~1262.99~2~1262.98~3~1262.88~1~1262.83~8~1263.06~1~1263.11~3~1263.43~1~1263.44~1~1263.45~3~~20261009161459~7.21~0.57~1282.00~1255.42~1263.00/35111/4453223189~35111~445322~0.28~19.39~~1282.00~1255.42~2.12~15788.53~15788.53~6.28~1381.37~1130.21~1.18~78~1268.34~17.73~19.18~~~0.07~445322.3189~25.2600~2~   A~GP-A~-6.39~2.10";
v_sz000001="51~平安银行~000001~11.59~11.78~11.78~1078106~440184~637921~11.59~2967~11.58~5655~11.57~1454~11.56~1027~11.55~3819~11.60~461~11.61~527~11.62~338~11.63~729~11.64~454~~20261009161500~-0.19~-1.61~11.89~11.58~11.59/1078106/1259717108~1078106~125972~0.56~5.18~~11.89~11.58~2.63~2249.12~2249.15~0.49~12.96~10.60~1.08~12413~11.68~4.38~5.28~~~0.18";
v_bj830799="62~艾融软件~830799~34.28~34.28~0.00~0~0~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~~20261009090000~0.00~0.00~0.00~0.00~34.28/0/0~0~0.00~0.00~210.69~C~0.00~0.00~0.00~40.38~71.91~18.30~-1~-1~0.00~0~0.00~~111.51~~~";
v_pv_none_match="1";
`

func TestGetQuoteTencent(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{"/utf8/": body(tencentQuotes)})
	text := call(t, ctx, getQuote, map[string]any{"symbols": []string{"600519", "830799", "000001", "600000"}})
	assert.Equal(t, `[{"代码":"600519","名称":"贵州茅台","最新价":1263.00,"涨跌幅":0.57,"涨跌额":7.21,"成交量":35111,`+
		`"成交额":4453223189,"振幅":2.12,"最高":1282.00,"最低":1255.42,"今开":1255.42,"昨收":1255.79,"换手率":0.28,`+
		`"市盈率-动态":17.73,"市净率":6.28,"总市值":1578853000000,"流通市值":1578853000000},`+
		`{"代码":"830799","名称":"艾融软件","最新价":34.28,"涨跌幅":0.00,"涨跌额":0.00,"成交量":0,"成交额":0,"振幅":0.00,`+
		`"最高":null,"最低":null,"今开":null,"昨收":34.28,"换手率":0.00,"市盈率-动态":null,"市净率":18.30,`+
		`"总市值":7191000000,"流通市值":4038000000},`+
		`{"代码":"000001","名称":"平安银行","最新价":11.59,"涨跌幅":-1.61,"涨跌额":-0.19,"成交量":1078106,`+
		`"成交额":1259717108,"振幅":2.63,"最高":11.89,"最低":11.58,"今开":11.78,"昨收":11.78,"换手率":0.56,`+
		`"市盈率-动态":4.38,"市净率":0.49,"总市值":224915000000,"流通市值":224912000000}]`, text)
	assert.Equal(t, 1, up.hits("/utf8/q=bj830799,sh600000,sh600519,sz000001"), "one request, codes sorted")
	assert.Zero(t, up.hits("/api/qt/ulist.np/get"), "East Money is only the fallback")
}

func TestGetQuoteTencentUnexpected(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/utf8/":               body(`<html>maintenance</html>`),
		"/api/qt/ulist.np/get": body(quoteFixture),
	})
	call(t, ctx, getQuote, map[string]any{"symbols": []string{"600519"}})
	assert.Equal(t, 1, up.hits("/api/qt/ulist.np/get"), "an unreadable answer falls back to East Money")
}

// refuse drops the connection, as East Money does to banned servers.
func refuse(w http.ResponseWriter, _ *http.Request) {
	if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
		_ = conn.Close()
	}
}

func TestEastMoneyUnreachable(t *testing.T) {
	_, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/clist/get":                refuse,
		"/api/qt/stock/fflow/daykline/get": refuse,
		"/api/qt/ulist.np/get":             refuse,
		"/appstock/app/newfqkline/get":     body(`{"code":0,"msg":"param error","data":[]}`),
		"/api/qt/stock/kline/get":          refuse,
	})
	const msg = "market data source unreachable from this server (East Money did not answer"
	assert.Contains(t, callErr(t, ctx, getBoard, map[string]any{}), msg)
	assert.Contains(t, callErr(t, ctx, getCapitalFlow, map[string]any{"scope": "market"}), msg)
	text := callErr(t, ctx, getQuote, map[string]any{"symbols": []string{"600519"}})
	assert.Contains(t, text, "quotes unavailable: Tencent: upstream returned HTTP 404")
	assert.Contains(t, text, msg)
	text = callErr(t, ctx, getKLine, map[string]any{"symbol": "600519"})
	assert.Contains(t, text, `k-line data unavailable: Tencent: unexpected Tencent K-line response (code 0, "param error")`)
	assert.Contains(t, text, msg)
}

// tencentKlineFixture holds three qfq daily bars and the close before them.
const tencentKlineFixture = `{"code":0,"msg":"","data":{"sh600519":{"qfqday":[
	["2026-09-30","1239.53","1258.62","1268.00","1236.05","38331.00",{},"0.31","479724.66",""],
	["2026-10-08","1252.90","1255.79","1258.00","1242.00","25168.00",{},"0.20","314541.32",""],
	["2026-10-09","1255.42","1263.00","1282.00","1255.42","35111.00",{"nd":"2026"},"0.28","445322.32",""]],
	"qt":{},"prec":"1243.88","version":"18"}}}`

func TestGetKLineTencent(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{"/appstock/app/newfqkline/get": body(tencentKlineFixture)})
	text := call(t, ctx, getKLine, map[string]any{"symbol": "600519", "days_back": 5})
	// East Money's derived columns come from the previous close.
	assert.Equal(t, `[{"日期":"2026-10-08","股票代码":"600519","开盘":1252.90,"收盘":1255.79,"最高":1258.00,"最低":1242.00,`+
		`"成交量":25168,"成交额":3145413200,"振幅":1.27,"涨跌幅":-0.22,"涨跌额":-2.83,"换手率":0.20},`+
		`{"日期":"2026-10-09","股票代码":"600519","开盘":1255.42,"收盘":1263.00,"最高":1282.00,"最低":1255.42,`+
		`"成交量":35111,"成交额":4453223200,"振幅":2.12,"涨跌幅":0.57,"涨跌额":7.21,"换手率":0.28}]`, text)
	// The 890-day window: at most 637 bars (one page), the last up to today.
	assert.Equal(t, "sh600519,day,2024-05-04,2026-10-11,637,qfq",
		up.last("/appstock/app/newfqkline/get").URL.Query().Get("param"))

	// The first fetched bar takes the close Tencent reports before it.
	rows := decode[[]map[string]any](t, call(t, ctx, getKLine, map[string]any{"symbol": "600519", "days_back": 365}))
	require.Len(t, rows, 3)
	assert.InDelta(t, 14.74, rows[0]["涨跌额"], 1e-9)
	assert.InDelta(t, 1.19, rows[0]["涨跌幅"], 1e-9)
	assert.InDelta(t, 2.57, rows[0]["振幅"], 1e-9)
	assert.Equal(t, 1, up.hits("/appstock/app/newfqkline/get"))
	assert.Zero(t, up.hits("/api/qt/stock/kline/get"), "East Money is only the fallback")
}

func TestGetKLineTencentSeries(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/appstock/app/newfqkline/get": func(w http.ResponseWriter, r *http.Request) {
			switch sym, _, _ := strings.Cut(r.URL.Query().Get("param"), ","); sym {
			case "bj920002": // a bar without a previous close
				_, _ = w.Write([]byte(`{"code":0,"msg":"","data":{"bj920002":{"hfqweek":[
					["2026-10-09","48.990","50.000","50.500","48.000","11237",{},"2.52","5528.02",""]],"prec":""}}}`))
			case "sz000002": // raw prices only
				_, _ = w.Write([]byte(`{"code":0,"msg":"","data":{"sz000002":{"week":[
					["2026-10-09","1","1","1","1","1",{},"1","1",""]]}}}`))
			default: // unknown codes get an empty plain series
				_, _ = w.Write([]byte(`{"code":0,"msg":"","data":{"sz000003":{"week":[]}}}`))
			}
		},
		"/api/qt/stock/kline/get": body(`{"rc":0,"data":{"klines":["2026-10-09,2,2,2,2,2,2,2,2,2,2"]}}`),
	})
	text := call(t, ctx, getKLine, map[string]any{"symbol": "920002", "period": "weekly", "adjust": "hfq", "days_back": 30})
	assert.Equal(t, `[{"日期":"2026-10-09","股票代码":"920002","开盘":48.990,"收盘":50.000,"最高":50.500,"最低":48.000,`+
		`"成交量":11237,"成交额":55280200,"振幅":null,"涨跌幅":null,"涨跌额":null,"换手率":2.52}]`, text)
	// Weekly bars come in one 5-year page.
	assert.Equal(t, "bj920002,week,2021-10-12,2026-10-11,262,hfq", up.last("/appstock/app/newfqkline/get").URL.Query().Get("param"))

	// Raw prices are not passed off as adjusted ones: East Money answers.
	rows := decode[[]map[string]any](t, call(t, ctx, getKLine, map[string]any{"symbol": "000002", "period": "weekly", "days_back": 30}))
	assert.InDelta(t, 2, rows[0]["收盘"], 1e-9)
	assert.Equal(t, 1, up.hits("/api/qt/stock/kline/get"))

	assert.Contains(t, callErr(t, ctx, getKLine, map[string]any{"symbol": "000003", "period": "weekly", "days_back": 30}),
		"no K-line data for 000003")
	assert.Equal(t, 1, up.hits("/api/qt/stock/kline/get"), "an unknown code needs no fallback")
}

// weekdayBars serves Tencent K-lines of a fake stock trading every weekday
// and closing at 10 plus the day of month in cents.
func weekdayBars(w http.ResponseWriter, r *http.Request) {
	p := strings.Split(r.URL.Query().Get("param"), ",")
	to, _ := time.Parse(time.DateOnly, p[3])
	count, _ := strconv.Atoi(p[4])
	var days []time.Time // newest first, one more than served for prec
	for d := to; len(days) <= count; d = d.AddDate(0, 0, -1) {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			days = append(days, d)
		}
	}
	price := func(d time.Time) string { return fmt.Sprintf("10.%02d", d.Day()) }
	bars := make([]string, count)
	for i, d := range days[:count] {
		bars[count-1-i] = fmt.Sprintf(`["%s","10.00","%s","11.00","9.00","100.00",{},"1.00","10.00"]`, d.Format(time.DateOnly), price(d))
	}
	_, _ = fmt.Fprintf(w, `{"code":0,"msg":"","data":{"%s":{"%s":[%s],"prec":"%s"}}}`,
		p[0], p[5]+p[1], strings.Join(bars, ","), price(days[count]))
}

func TestGetKLineTencentPages(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{"/appstock/app/newfqkline/get": weekdayBars})
	rows := decode[[]map[string]any](t, call(t, ctx, getKLine, map[string]any{"symbol": "600519", "days_back": 1825}))
	weekdays := 0
	for d := time.Date(2021, 10, 12, 0, 0, 0, 0, time.UTC); !d.After(time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC)); d = d.AddDate(0, 0, 1) {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			weekdays++
		}
	}
	require.Len(t, rows, weekdays, "every bar in the range, across pages")
	assert.Equal(t, "2021-10-12", rows[0]["日期"])
	assert.Equal(t, "2026-10-09", rows[len(rows)-1]["日期"])
	// 640 bars per request: 1305 wanted take three pages, each ending the
	// day before the previous one began.
	assert.Equal(t, 3, up.hits("/appstock/app/newfqkline/get"))
	for i := 1; i < len(rows); i++ {
		prev, cur := rows[i-1]["收盘"].(float64), rows[i]["收盘"].(float64)
		require.InDelta(t, cur-prev, rows[i]["涨跌额"], 1e-9, rows[i]["日期"])
	}
	assert.InDelta(t, 10.12-10.11, rows[0]["涨跌额"], 1e-9, "the bar before the range is fetched too")
}

func TestGetIndexTencent(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/utf8/":                       body(`v_sh000001="1~上证指数~000001~3813.79~3811.90~3804.09~535149921~0~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~0.00~0~~20261009161400~1.89~0.05~3824.71~3754.14~3813.79/535149921/888561198264~535149921~88856120~1.10~16.59~~3824.71~3754.14~1.85~598122.40~674203.06~0.00~-1~-1~1.22~0~3793.71~~~~~";`),
		"/appstock/app/newfqkline/get": weekdayBars,
	})
	text := call(t, ctx, getIndex, map[string]any{"indices": []string{"上证指数"}, "history": "30d"})
	assert.True(t, strings.HasPrefix(text, `{"spot":[{"代码":"000001","名称":"上证指数","最新价":3813.79,"涨跌幅":0.05,`+
		`"涨跌额":1.89,"成交量":535149921,"成交额":888561198264,"振幅":1.85,"最高":3824.71,"最低":3754.14,"今开":3804.09,`+
		`"昨收":3811.90,"量比":1.22}],"history":{"上证指数":[{"日期":"2026-08-31","开盘":10.00,"收盘":10.31,`), text)
	out := decode[struct {
		History map[string][]map[string]any `json:"history"`
	}](t, text)
	assert.Len(t, out.History["上证指数"], 30, "the last 30 of the 45 days' 32 weekdays")
	assert.Equal(t, "sh000001,day,2026-08-27,2026-10-11,34,", up.last("/appstock/app/newfqkline/get").URL.Query().Get("param"))
	assert.Equal(t, 1, up.hits("/utf8/q=sh000001,sh000300,sh000905,sh000852,sz399001,sz399006,sh000688"))
}

func TestGetBoard(t *testing.T) {
	desc := `{"rc":0,"data":{"total":100,"diff":[
		{"f2":1,"f3":"-","f4":0,"f8":1,"f12":"BK0000","f14":"无数据","f20":1,"f104":0,"f105":0,"f128":"-","f136":"-"},
		{"f2":1000.5,"f3":5.1,"f4":48.6,"f8":3.2,"f12":"BK0477","f14":"酿酒行业","f20":3000000000000,"f104":30,"f105":2,"f128":"贵州茅台","f136":10.01},
		{"f2":800,"f3":3.2,"f4":20,"f8":2.1,"f12":"BK1036","f14":"半导体","f20":2000,"f104":20,"f105":5,"f128":"中芯国际","f136":8.5}]}}`
	asc := `{"rc":0,"data":{"total":100,"diff":[
		{"f2":500,"f3":-4.0,"f4":-20,"f8":1.1,"f12":"BK0475","f14":"银行","f20":100,"f104":1,"f105":40,"f128":"平安银行","f136":-0.5},
		{"f2":600,"f3":-1.5,"f4":-9,"f8":1.0,"f12":"BK0451","f14":"房地产开发","f20":200,"f104":5,"f105":60,"f128":"万科A","f136":1.2}]}}`
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/qt/clist/get": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("po") == "1" {
				_, _ = w.Write([]byte(desc))
			} else {
				_, _ = w.Write([]byte(asc))
			}
		},
	})
	text := call(t, ctx, getBoard, map[string]any{"top": 2})
	assert.True(t, strings.HasPrefix(text, `{"kind":"industry","gainers":[{"排名":1,"板块名称":"酿酒行业","板块代码":"BK0477",`+
		`"最新价":1000.5,"涨跌额":48.6,"涨跌幅":5.1,"总市值":3000000000000,"换手率":3.2,"上涨家数":30,"下跌家数":2,`+
		`"领涨股票":"贵州茅台","领涨股票-涨跌幅":10.01},`), text)
	out := decode[struct {
		Gainers []map[string]any `json:"gainers"`
		Losers  []map[string]any `json:"losers"`
	}](t, text)
	require.Len(t, out.Gainers, 2)
	assert.Equal(t, "半导体", out.Gainers[1]["板块名称"], "a board without a change figure counts as zero")
	require.Len(t, out.Losers, 2)
	assert.Equal(t, "银行", out.Losers[0]["板块名称"])
	assert.EqualValues(t, 100, out.Losers[0]["排名"])
	assert.EqualValues(t, 99, out.Losers[1]["排名"])

	q := up.last("/api/qt/clist/get").URL.Query()
	assert.Equal(t, "m:90 t:2 f:!50", q.Get("fs"))
	assert.Equal(t, "f3", q.Get("fid"))
	assert.Equal(t, "60", q.Get("pz"))
	assert.Equal(t, 2, up.hits("/api/qt/clist/get"))

	text = call(t, ctx, getBoard, map[string]any{"kind": "concept", "top": 50})
	assert.Equal(t, "m:90 t:3 f:!50", up.last("/api/qt/clist/get").URL.Query().Get("fs"))
	assert.Len(t, decode[struct {
		Gainers []any `json:"gainers"`
	}](t, text).Gainers, 3)
	call(t, ctx, getBoard, map[string]any{"kind": "concept", "top": 1})
	assert.Equal(t, 4, up.hits("/api/qt/clist/get"), "one fetch per kind serves every top")

	assert.Contains(t, callErr(t, ctx, getBoard, map[string]any{"top": 51}), "validation error")
	assert.Contains(t, callErr(t, ctx, getBoard, map[string]any{"kind": "region"}), "validation error")
}

const flowFixture = `{"rc":0,"data":{"code":"x","klines":[
	"2026-09-30,533565520.0,-539065.0,-533026464.0,121427904.0,412137616.0,11.12,-0.01,-11.11,2.53,8.59,1258.62,1.86,0.00,0.00",
	"2026-10-08,-126323568.0,-280648.0,126604240.0,-102005984.0,-24317584.0,-4.02,-0.01,4.03,-3.24,-0.77,1255.79,-0.22,0.00,0.00",
	"2026-10-09,275143840.0,-465602.0,-274678240.0,174222464.0,100921376.0,6.18,-0.01,-6.17,3.91,2.27,1263.00,0.57,9000.10,-0.30"]}}`

func TestGetCapitalFlow(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{"/api/qt/stock/fflow/daykline/get": body(flowFixture)})
	text := call(t, ctx, getCapitalFlow, map[string]any{"scope": "stock", "symbol": "000001", "days": 2})
	assert.Equal(t, `[{"日期":"2026-10-08","收盘价":1255.79,"涨跌幅":-0.22,"主力净流入-净额":-126323568.0,"主力净流入-净占比":-4.02,`+
		`"超大单净流入-净额":-24317584.0,"超大单净流入-净占比":-0.77,"大单净流入-净额":-102005984.0,"大单净流入-净占比":-3.24,`+
		`"中单净流入-净额":126604240.0,"中单净流入-净占比":4.03,"小单净流入-净额":-280648.0,"小单净流入-净占比":-0.01},`+
		`{"日期":"2026-10-09","收盘价":1263.00,"涨跌幅":0.57,"主力净流入-净额":275143840.0,"主力净流入-净占比":6.18,`+
		`"超大单净流入-净额":100921376.0,"超大单净流入-净占比":2.27,"大单净流入-净额":174222464.0,"大单净流入-净占比":3.91,`+
		`"中单净流入-净额":-274678240.0,"中单净流入-净占比":-6.17,"小单净流入-净额":-465602.0,"小单净流入-净占比":-0.01}]`, text)
	q := up.last("/api/qt/stock/fflow/daykline/get").URL.Query()
	assert.Equal(t, "0.000001", q.Get("secid"))
	assert.Equal(t, "30", q.Get("lmt"))
	assert.Empty(t, q.Get("secid2"))

	text = call(t, ctx, getCapitalFlow, map[string]any{"scope": "market"})
	rows := decode[[]map[string]any](t, text)
	require.Len(t, rows, 3, "fewer lines than the default 5 days")
	assert.True(t, strings.HasPrefix(text, `[{"日期":"2026-09-30","上证-收盘价":1258.62,"上证-涨跌幅":1.86,"深证-收盘价":0.00,"深证-涨跌幅":0.00,"主力净流入-净额":`), text)
	assert.InDelta(t, 9000.10, rows[2]["深证-收盘价"], 1e-9)
	q = up.last("/api/qt/stock/fflow/daykline/get").URL.Query()
	assert.Equal(t, "1.000001", q.Get("secid"))
	assert.Equal(t, "0.399001", q.Get("secid2"))

	assert.Contains(t, callErr(t, ctx, getCapitalFlow, map[string]any{"scope": "stock"}), "symbol is required when scope='stock'")
	assert.Contains(t, callErr(t, ctx, getCapitalFlow, map[string]any{"scope": "sector"}), "validation error")
	assert.Contains(t, callErr(t, ctx, getCapitalFlow, map[string]any{"scope": "market", "days": 31}), "validation error")
}

func TestGetCapitalFlowNoData(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{"/api/qt/stock/fflow/daykline/get": body(`{"rc":0,"data":null}`)})
	in := map[string]any{"scope": "stock", "symbol": "600000"}
	assert.Contains(t, callErr(t, ctx, getCapitalFlow, in), "no capital flow data for 600000")
	assert.Contains(t, callErr(t, ctx, getCapitalFlow, in), "no capital flow data for 600000")
	assert.Equal(t, 1, up.hits("/api/qt/stock/fflow/daykline/get"), "an unknown code is cached too")
}

func TestGetNews(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/search/jsonp": func(w http.ResponseWriter, r *http.Request) {
			cb := r.URL.Query().Get("cb")
			_, _ = w.Write([]byte(cb + `({"code":0,"msg":"OK","result":{"cmsArticleWebOld":[
				{"date":"2026-10-06 08:44:00","code":"111","title":"贵州茅台(<em>600519</em>)：今日暂停！","content":"近日，<em>600519</em>旗下\u3000公告\r\n维护 & 升级","mediaName":"证券时报网","url":""},
				{"date":"2026-10-09 17:57:00","code":"222","title":"t2","content":"c2","mediaName":"m","url":"http://stock.eastmoney.com/a/222.html"}]}})`))
		},
		"/comm/web/getFastNewsList": body(`{"code":"1","message":"success","data":{"fastNewsList":[
			{"title":"标题1","summary":"摘要1","showTime":"2026-10-11 02:50:55","code":"333"},
			{"title":"标题2","summary":"摘要2","showTime":"2026-10-11 02:40:31","code":"444"}]}}`),
	})
	text := call(t, ctx, getNews, map[string]any{"scope": "stock", "symbol": "SH600519"})
	assert.Equal(t, `[{"关键词":"600519","新闻标题":"贵州茅台600519：今日暂停！","新闻内容":"近日，600519旗下公告 维护 & 升级",`+
		`"发布时间":"2026-10-06 08:44:00","文章来源":"证券时报网","新闻链接":"http://finance.eastmoney.com/a/111.html"},`+
		`{"关键词":"600519","新闻标题":"t2","新闻内容":"c2","发布时间":"2026-10-09 17:57:00","文章来源":"m",`+
		`"新闻链接":"http://stock.eastmoney.com/a/222.html"}]`, text)
	req := up.last("/search/jsonp")
	assert.Equal(t, "*/*", req.Header.Get("Accept"))
	assert.Equal(t, newsCallback, req.URL.Query().Get("cb"))
	var param struct {
		Keyword string `json:"keyword"`
		Param   struct {
			Web struct {
				PageSize int `json:"pageSize"`
			} `json:"cmsArticleWebOld"`
		} `json:"param"`
	}
	require.NoError(t, json.Unmarshal([]byte(req.URL.Query().Get("param")), &param))
	assert.Equal(t, "600519", param.Keyword)
	assert.Equal(t, 50, param.Param.Web.PageSize)

	text = call(t, ctx, getNews, map[string]any{"scope": "stock", "symbol": "600519", "limit": 1})
	assert.Len(t, decode[[]any](t, text), 1)
	assert.Equal(t, 1, up.hits("/search/jsonp"))

	text = call(t, ctx, getNews, map[string]any{"scope": "macro", "limit": 1})
	assert.Equal(t, `[{"标题":"标题1","摘要":"摘要1","发布时间":"2026-10-11 02:50:55","链接":"https://finance.eastmoney.com/a/333.html"}]`, text)
	q := up.last("/comm/web/getFastNewsList").URL.Query()
	assert.Equal(t, "web_724", q.Get("biz"))
	assert.Equal(t, "102", q.Get("fastColumn"))
	assert.Equal(t, "50", q.Get("pageSize"))

	assert.Contains(t, callErr(t, ctx, getNews, map[string]any{"scope": "stock"}), "symbol is required")
	assert.Contains(t, callErr(t, ctx, getNews, map[string]any{"scope": "world"}), "validation error")
	assert.Contains(t, callErr(t, ctx, getNews, map[string]any{"scope": "macro", "limit": 51}), "validation error")
}

func TestGetNewsSearchError(t *testing.T) {
	_, ctx := setup(t, map[string]http.HandlerFunc{
		"/search/jsonp": body(`cb({"code":400,"msg":"error: Bad Request","result":null})`),
	})
	assert.Contains(t, callErr(t, ctx, getNews, map[string]any{"scope": "stock", "symbol": "600519"}),
		"news search failed: error: Bad Request (code 400)")
}

func TestGetAnnouncement(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/security/ann": body(`{"data":{"list":[
			{"art_code":"AN1","title":"建科院:决议公告","notice_date":"2026-10-09 00:00:00",
			 "codes":[{"ann_type":"A,CYB","short_name":"建科院","stock_code":"300675"}],
			 "columns":[{"column_code":"001","column_name":"股东大会决议公告"}]},
			{"art_code":"AN2","title":"中国平安:H股公告","notice_date":"2026-10-09 00:00:00",
			 "codes":[{"ann_type":"H","short_name":"中国平安H","stock_code":"02318"},{"ann_type":"A,SHA","short_name":"中国平安","stock_code":"601318"}],
			 "columns":[]}],"total_hits":2},"success":1}`),
	})
	text := call(t, ctx, getAnnouncement, map[string]any{"on_date": "20261009"})
	assert.Equal(t, `[{"代码":"300675","名称":"建科院","公告标题":"建科院:决议公告","公告类型":"股东大会决议公告","公告日期":"2026-10-09",`+
		`"网址":"https://data.eastmoney.com/notices/detail/300675/AN1.html"},`+
		`{"代码":"601318","名称":"中国平安","公告标题":"中国平安:H股公告","公告类型":"","公告日期":"2026-10-09",`+
		`"网址":"https://data.eastmoney.com/notices/detail/601318/AN2.html"}]`, text)
	q := up.last("/api/security/ann").URL.Query()
	assert.Equal(t, "2026-10-09", q.Get("begin_time"))
	assert.Equal(t, "2026-10-09", q.Get("end_time"))
	assert.Equal(t, "100", q.Get("page_size"))
	assert.Equal(t, "A", q.Get("ann_type"))

	text = call(t, ctx, getAnnouncement, map[string]any{"limit": 1})
	assert.Len(t, decode[[]any](t, text), 1)
	assert.Equal(t, "2026-10-11", up.last("/api/security/ann").URL.Query().Get("begin_time"), "today in Shanghai")

	call(t, ctx, getAnnouncement, map[string]any{"on_date": "2026-10-09", "limit": 1})
	assert.Equal(t, 2, up.hits("/api/security/ann"), "the day's page is cached")

	assert.Contains(t, callErr(t, ctx, getAnnouncement, map[string]any{"on_date": "yesterday"}), "cannot parse date")
	assert.Contains(t, callErr(t, ctx, getAnnouncement, map[string]any{"limit": 101}), "validation error")
}

func TestGetAnnouncementEmptyDay(t *testing.T) {
	_, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/security/ann": body(`{"data":{"list":[],"total_hits":0},"success":1}`),
	})
	assert.Equal(t, `[]`, call(t, ctx, getAnnouncement, map[string]any{}))
}

// financialsPage mimics 10jqka's finance page: GBK HTML whose data JSON is
// ASCII with \u escapes.
const financialsPage = `<html><head><meta charset="gbk"></head><body>
<p class="main">{"ignored":true}</p>
<p id="main">{"title":["\u79d1\u76ee\\\u65f6\u95f4",["\u51c0\u5229\u6da6","\u5143",0,false,true],"EPS &amp; more"],
"report":[["2026-06-30","2025-12-31","2025-06-30"],["445.17\u4ebf","823.20\u4ebf",false],["35.57","65.66",null]],
"simple":[["2026-06-30"],["172.74\u4ebf"],["13.81"]],
"year":[[2025,2024],["823.20\u4ebf","862.28\u4ebf"],["65.66","68.64"]]}</p>
</body></html>`

func TestGetFinancials(t *testing.T) {
	up, ctx := setup(t, map[string]http.HandlerFunc{"/600519/finance.html": body(financialsPage)})
	text := call(t, ctx, getFinancials, map[string]any{"symbol": "600519.SH", "limit": 2})
	// The most recent periods, oldest first.
	assert.Equal(t, `[{"报告期":"2025-12-31","净利润":"823.20亿","EPS & more":"65.66"},`+
		`{"报告期":"2026-06-30","净利润":"445.17亿","EPS & more":"35.57"}]`, text)
	assert.Equal(t, "*/*", up.last("/600519/finance.html").Header.Get("Accept"))

	text = call(t, ctx, getFinancials, map[string]any{"symbol": "600519"})
	assert.Equal(t, `[{"报告期":"2025-06-30","净利润":false,"EPS & more":null},`+
		`{"报告期":"2025-12-31","净利润":"823.20亿","EPS & more":"65.66"},`+
		`{"报告期":"2026-06-30","净利润":"445.17亿","EPS & more":"35.57"}]`, text)
	assert.Equal(t, 1, up.hits("/600519/finance.html"))

	text = call(t, ctx, getFinancials, map[string]any{"symbol": "600519", "indicator": "按年度"})
	assert.Equal(t, `[{"报告期":2024,"净利润":"862.28亿","EPS & more":"68.64"},{"报告期":2025,"净利润":"823.20亿","EPS & more":"65.66"}]`, text)
	text = call(t, ctx, getFinancials, map[string]any{"symbol": "600519", "indicator": "按单季度"})
	assert.Equal(t, `[{"报告期":"2026-06-30","净利润":"172.74亿","EPS & more":"13.81"}]`, text)
	assert.Equal(t, 1, up.hits("/600519/finance.html"), "one page serves every cadence")

	assert.Contains(t, callErr(t, ctx, getFinancials, map[string]any{"symbol": "600519", "indicator": "按月"}), "validation error")
	assert.Contains(t, callErr(t, ctx, getFinancials, map[string]any{"symbol": "600519", "limit": 41}), "validation error")
}

func TestGetFinancialsMissing(t *testing.T) {
	_, ctx := setup(t, map[string]http.HandlerFunc{
		"/000001/finance.html": body(`<html><body>not found</body></html>`),
		"/000002/finance.html": body(`<p id="main">{"title":["x"],"report":[]}</p>`),
	})
	assert.Contains(t, callErr(t, ctx, getFinancials, map[string]any{"symbol": "000001"}), "no financial data on 10jqka's page for 000001")
	assert.Contains(t, callErr(t, ctx, getFinancials, map[string]any{"symbol": "000002"}), "no financials returned for 000002")
}

func TestIsTradingDay(t *testing.T) {
	month := func(m string) string {
		switch m {
		case "2026-10":
			return `{"data":[{"zrxh":5,"jybz":"1","jyrq":"2026-10-09"},{"zrxh":6,"jybz":"0","jyrq":"2026-10-10"},` +
				`{"zrxh":7,"jybz":"0","jyrq":"2026-10-11"},{"zrxh":1,"jybz":"1","jyrq":"2026-10-12"}],"nowdate":"2026-10-11"}`
		}
		return `{"data":[],"nowdate":"2026-10-11"}`
	}
	up, ctx := setup(t, map[string]http.HandlerFunc{
		"/api/report/exchange/onepersistenthour/monthList": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(month(r.URL.Query().Get("month"))))
		},
	})
	assert.Equal(t, `{"date":"2026-10-11","is_trading_day":false}`, call(t, ctx, isTradingDay, map[string]any{}))
	assert.Equal(t, `{"date":"2026-10-09","is_trading_day":true}`, call(t, ctx, isTradingDay, map[string]any{"on_date": "2026/10/09"}))
	assert.Equal(t, `{"date":"2026-10-12","is_trading_day":true}`, call(t, ctx, isTradingDay, map[string]any{"on_date": "20261012"}))
	assert.Equal(t, 1, up.hits("/api/report/exchange/onepersistenthour/monthList"), "a month is fetched once")
	assert.Equal(t, "2026-10", up.last("/api/report/exchange/onepersistenthour/monthList").URL.Query().Get("month"))

	assert.Contains(t, callErr(t, ctx, isTradingDay, map[string]any{"on_date": "2027-01-04"}),
		"no A-share trading calendar for 2027-01")
	assert.Contains(t, callErr(t, ctx, isTradingDay, map[string]any{"on_date": "Oct 9"}), `cannot parse date: "Oct 9"`)
}

func TestRecordMarshal(t *testing.T) {
	b, err := json.Marshal(map[string]any{"r": record{{"b", 1}, {"a", "<&>"}, {"c", nil}}})
	require.NoError(t, err)
	assert.Equal(t, `{"r":{"b":1,"a":"\u003c\u0026\u003e","c":null}}`, string(b))
	b, err = marshal([]record{{{"b", json.Number("1.50")}, {"a", "<&>"}}, {}})
	require.NoError(t, err)
	assert.Equal(t, `[{"b":1.50,"a":"<&>"},{}]`, string(b))
}
