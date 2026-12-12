// Package cnstock provides China A-share market data: real-time quotes,
// K-lines, indices, industry and concept boards, capital flow, news,
// announcements, financial metrics and the trading calendar.
//
// The Python toolset went through the akshare library, which scrapes East
// Money. East Money's quote hosts (push2, push2his) drop connections from
// overseas servers after a handful of requests, so quotes, index values and
// K-lines come from Tencent first (qt.gtimg.cn, web.ifzq.gtimg.cn) with East
// Money as the fallback. Boards and capital flow exist only on East Money.
// News and announcements use East Money hosts that stay reachable, and
// financials come from 10jqka. The trading calendar is the Shenzhen Stock
// Exchange's month calendar instead of Sina's JS-encrypted file, which
// needed a JavaScript engine to decode; it is the exchange's own and lists
// the rest of the current year too.
//
// Every call asks only for what it needs: quotes are fetched by code
// instead of paging through the whole market, boards come pre-sorted from
// upstream, announcements stop at the first page.
//
// These free endpoints rate-limit and ban by IP, so results are shared
// process-wide for seconds (live quotes) to hours (financials), and every
// upstream request counts against a toolset-wide limit.
package cnstock

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crestalnetwork/intentkit/server/tool"
)

//go:embed cn_stock.svg
var icon []byte

// Upstream base URLs; variables so tests can point them at a fake.
var (
	tcQuoteURL    = "https://qt.gtimg.cn"
	tcKlineURL    = "https://web.ifzq.gtimg.cn"
	emQuoteURL    = "https://push2.eastmoney.com"
	emHistoryURL  = "https://push2his.eastmoney.com"
	emSearchURL   = "https://search-api-web.eastmoney.com"
	emFastNewsURL = "https://np-weblist.eastmoney.com"
	emNoticeURL   = "https://np-anotice-stock.eastmoney.com"
	thsURL        = "https://basic.10jqka.com.cn"
	szseURL       = "https://www.szse.cn"
)

func init() {
	tool.Register(&tool.Toolset{
		Name:  "cn_stock",
		Title: "China A-Share",
		Description: "Real-time and historical market data for Chinese A-shares (Shanghai/Shenzhen/Beijing) " +
			"— quotes, K-lines, indices, boards, capital flow, news, announcements, financials, " +
			"and trading-day calendar.",
		Tags:     []string{"Analytics", "Stocks", "China"},
		Icon:     "cn_stock.svg",
		IconData: icon,
		Tools: []*tool.Tool{
			getQuote, getKLine, getIndex, getBoard, getCapitalFlow,
			getNews, getAnnouncement, getFinancials, isTradingDay,
		},
	})
}

// All agents share one upstream budget, as the Python toolset's category
// limit did.
const (
	upstreamLimit  = 60
	upstreamWindow = time.Minute
)

// browserHeaders go on every request, as a browser (and akshare) sends
// them: the upstreams turn away obvious bots, and some answer an Accept of
// application/json with 406.
var browserHeaders = map[string]string{
	"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36",
	"Accept": "*/*",
}

// cnZone is the exchanges' wall clock (Asia/Shanghai, no DST since 1991); a
// fixed zone needs no tzdata in the image.
var cnZone = time.FixedZone("CST", 8*60*60)

// now is the clock; a variable so tests can fix it.
var now = time.Now

// todayCN returns today's date on the exchanges' clock, whatever the
// server's zone.
func todayCN() time.Time {
	y, m, d := now().In(cnZone).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, cnZone)
}

// parseDate reads a date given as YYYY-MM-DD, YYYYMMDD or YYYY/MM/DD.
func parseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{"2006-01-02", "20060102", "2006/01/02"} {
		if t, err := time.ParseInLocation(layout, s, cnZone); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot parse date: %q", s)
}

// dateArg reads an optional date argument, defaulting to today.
func dateArg(s string) (time.Time, error) {
	if strings.TrimSpace(s) == "" {
		return todayCN(), nil
	}
	return parseDate(s)
}

// newTool builds a read-only cn_stock tool.
func newTool[In any](spec tool.Spec, run func(context.Context, In) (tool.Result, error)) *tool.Tool {
	spec.Parallel = true
	return tool.New(spec, run)
}

// normalizeSymbol strips an exchange prefix or suffix and returns the bare
// 6-digit code. It accepts "600519", "sh600519", "SH600519" and "600519.SH".
func normalizeSymbol(symbol string) (string, error) {
	s := strings.ToUpper(strings.TrimSpace(symbol))
	for _, prefix := range []string{"SH", "SZ", "BJ"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			s = rest
			break
		}
	}
	s, _, _ = strings.Cut(s, ".")
	if len(s) != 6 || strings.Trim(s, "0123456789") != "" {
		return "", fmt.Errorf("invalid A-share code: %q (expect 6 digits)", symbol)
	}
	return s, nil
}

// stockArg reads the symbol a scope='stock' call requires.
func stockArg(symbol string) (string, error) {
	if symbol == "" {
		return "", fmt.Errorf("symbol is required when scope='stock'")
	}
	return normalizeSymbol(symbol)
}

// symbol is a security: its market ("sh", "sz" or "bj") and code.
type symbol struct {
	market, code string
}

// tencent is Tencent's name of the security, e.g. "sh600519".
func (s symbol) tencent() string { return s.market + s.code }

// secid is East Money's id: market 1 is Shanghai, 0 Shenzhen and Beijing.
func (s symbol) secid() string {
	if s.market == "sh" {
		return "1." + s.code
	}
	return "0." + s.code
}

// stockSymbol returns the symbol of a 6-digit A-share code.
func stockSymbol(code string) (symbol, error) {
	var market string
	switch {
	// 920xxx is the Beijing prefix for listings since 2025; other 9xxxxx
	// codes are Shanghai B-shares, not A-shares.
	case strings.HasPrefix(code, "92"):
		market = "bj"
	case code[0] == '6':
		market = "sh"
	case code[0] == '0' || code[0] == '3':
		market = "sz"
	case code[0] == '4' || code[0] == '8':
		market = "bj"
	default:
		return symbol{}, fmt.Errorf("cannot infer market for code %s", code)
	}
	return symbol{market, code}, nil
}

// intArg applies an optional integer argument's default (when zero) and
// range.
func intArg(name string, v, def, lo, hi int) (int, error) {
	if v == 0 {
		return def, nil
	}
	if v < lo || v > hi {
		return 0, fmt.Errorf("validation error: %s must be between %d and %d", name, lo, hi)
	}
	return v, nil
}

// enumArg checks a string argument against its allowed values.
func enumArg(name, v string, allowed ...string) (string, error) {
	if !slices.Contains(allowed, v) {
		return "", fmt.Errorf("validation error: %s must be one of %q", name, allowed)
	}
	return v, nil
}

// lookupArg maps a string argument through the table of its allowed values.
func lookupArg[T any](name, v string, table map[string]T) (T, error) {
	t, ok := table[v]
	if !ok {
		return t, fmt.Errorf("validation error: %s must be one of %q", name, slices.Sorted(maps.Keys(table)))
	}
	return t, nil
}

// field is one column of a record.
type field struct {
	key string
	val any
}

// record is one table row whose columns keep their order in JSON, like the
// pandas records the Python tools returned.
type record []field

// MarshalJSON renders the record as an object in column order, without
// HTML escaping.
func (r record) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	encode := func(v any) error {
		if err := enc.Encode(v); err != nil {
			return err
		}
		b.Truncate(b.Len() - 1) // Encode's newline
		return nil
	}
	b.WriteByte('{')
	for i, f := range r {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := encode(f.key); err != nil {
			return nil, err
		}
		b.WriteByte(':')
		switch v := f.val.(type) {
		case nil:
			b.WriteString("null")
		case json.Number: // validated by number or a decoder
			b.WriteString(string(v))
		default:
			if err := encode(v); err != nil {
				return nil, err
			}
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshal is json.Marshal without HTML escaping: news and announcement
// text keeps its "&" and "<" readable.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// jsonResult renders v as the tool's compact JSON result.
func jsonResult(v any) (tool.Result, error) {
	b, err := marshal(v)
	if err != nil {
		return tool.Result{}, err
	}
	return tool.Text(string(b)), nil
}

// number converts an upstream numeric text to a JSON number, keeping its
// digits. Placeholders such as "-" become null, as pandas
// to_numeric(errors="coerce") made them.
func number(s string) any {
	s = strings.TrimSpace(s)
	if s != "" && (s[0] == '-' || s[0] >= '0' && s[0] <= '9') && json.Valid([]byte(s)) {
		return json.Number(s)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f
	}
	return nil
}

// rawNumber is number for a JSON value that may be a number or a string.
func rawNumber(raw json.RawMessage) any {
	return number(rawString(raw))
}

// rawString returns a JSON string's text, or the literal of any other
// value ("" for null or nothing).
func rawString(raw json.RawMessage) string {
	t := strings.TrimSpace(string(raw))
	if strings.HasPrefix(t, `"`) {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	if t == "null" {
		return ""
	}
	return t
}

// floatOf reads a numeric value for sorting; non-numbers count as zero.
func floatOf(v any) float64 {
	switch n := v.(type) {
	case json.Number:
		f, _ := n.Float64()
		return f
	case float64:
		return n
	}
	return 0
}

// limit counts one upstream request against the toolset-wide budget.
func limit(ctx context.Context) error {
	return tool.RateLimit(ctx, "cn_stock", upstreamLimit, upstreamWindow)
}

// request describes a GET of an upstream URL with the browser headers plus
// extra ones.
func request(rawURL string, q url.Values, extra map[string]string) tool.Request {
	headers := maps.Clone(browserHeaders)
	maps.Copy(headers, extra)
	return tool.Request{URL: rawURL, Query: q, Headers: headers}
}

// fetch GETs one upstream URL with the shared client and returns the body
// of a 2xx response.
func fetch(ctx context.Context, rawURL string, q url.Values, extra map[string]string) ([]byte, error) {
	if err := limit(ctx); err != nil {
		return nil, err
	}
	return tool.Do(ctx, tool.ScopeFrom(ctx).Env.HTTP, request(rawURL, q, extra))
}

// fetchJSON is fetch decoding a JSON body into out.
func fetchJSON(ctx context.Context, rawURL string, q url.Values, out any) error {
	if err := limit(ctx); err != nil {
		return err
	}
	return tool.DoJSONWith(ctx, tool.ScopeFrom(ctx).Env.HTTP, request(rawURL, q, nil), out)
}

// East Money tokens the web pages send (akshare sends the same).
const (
	emQuoteToken = "bd1d9ddb04089700cf9c27f6f7426281"
	emKlineToken = "7eea3edcaed734bea9cbfc24409ed989"
	emFlowToken  = "b2884a393a59ad64002292a3e90d46a5"
)

// emList is the response of East Money's quote list endpoints (clist and
// ulist with np=1). Data is null when nothing matched.
type emList struct {
	Data *struct {
		Total int                          `json:"total"`
		Diff  []map[string]json.RawMessage `json:"diff"`
	} `json:"data"`
}

func (l emList) rows() []map[string]json.RawMessage {
	if l.Data == nil {
		return nil
	}
	return l.Data.Diff
}

// conversion says how a column's upstream value becomes output.
type conversion int

const (
	asNumber conversion = iota
	asText
	// asPrice: Tencent reports a price not traded yet as zero; it is null.
	asPrice
	// asAmount: Tencent's "price/volume/amount" field, amount in yuan.
	asAmount
	// asCap: Tencent reports market caps in 100 million yuan.
	asCap
)

// column maps an output column to its East Money field and its position
// in Tencent's "~"-separated quote (East Money values need no conversion
// beyond text or number).
type column struct {
	name string
	em   string
	tc   int
	conv conversion
}

// emRecord builds a record from an East Money quote list entry.
func emRecord(row map[string]json.RawMessage, cols []column) record {
	r := make(record, 0, len(cols))
	for _, c := range cols {
		if c.conv == asText {
			r = append(r, field{c.name, rawString(row[c.em])})
		} else {
			r = append(r, field{c.name, rawNumber(row[c.em])})
		}
	}
	return r
}

// emFields lists the East Money fields cols read, for the request.
func emFields(cols []column) string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.em
	}
	return strings.Join(names, ",")
}

// fetchEM is fetchJSON for East Money's quote hosts, which drop
// connections from many overseas servers: a failed connection says so.
func fetchEM(ctx context.Context, rawURL string, q url.Values, out any) error {
	err := fetchJSON(ctx, rawURL, q, out)
	if ue := (*url.Error)(nil); errors.As(err, &ue) {
		return fmt.Errorf("market data source unreachable from this server "+
			"(East Money did not answer; it blocks many overseas servers): %w", err)
	}
	return err
}

// withFallback returns the Tencent fetch's result, or East Money's when
// Tencent fails upstream (hitting our own rate limit is no such failure).
func withFallback[T any](what string, tencent, eastMoney func() (T, error)) (T, error) {
	v, err := tencent()
	var limited tool.ErrRateLimited
	if err == nil || errors.As(err, &limited) {
		return v, err
	}
	v, emErr := eastMoney()
	if emErr != nil {
		return v, fmt.Errorf("%s unavailable: Tencent: %v; East Money: %w", what, err, emErr)
	}
	return v, nil
}

// lineColumn names a value of an East Money comma-separated line by
// position; position 0 is the date.
type lineColumn struct {
	name string
	pos  int
}

// lineRecord turns a kline or fund-flow line into a record: the date stays
// text, other values become numbers, missing ones null.
func lineRecord(line string, cols []lineColumn) record {
	parts := strings.Split(line, ",")
	r := make(record, len(cols))
	for i, c := range cols {
		var v any
		switch {
		case c.pos >= len(parts):
		case c.pos == 0:
			v = parts[0]
		default:
			v = number(parts[c.pos])
		}
		r[i] = field{c.name, v}
	}
	return r
}

// lineRecords turns lines into records.
func lineRecords(lines []string, cols []lineColumn) []record {
	rows := make([]record, len(lines))
	for i, line := range lines {
		rows[i] = lineRecord(line, cols)
	}
	return rows
}

// fetchLines reads the lines of an East Money kline-style endpoint
// (klines, fund flow); nil when the security is unknown.
func fetchLines(ctx context.Context, rawURL string, q url.Values) ([]string, error) {
	var resp struct {
		Data *struct {
			Klines []string `json:"klines"`
		} `json:"data"`
	}
	if err := fetchEM(ctx, rawURL, q, &resp); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		return nil, nil
	}
	return resp.Data.Klines, nil
}
