package cnstock

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/shopspring/decimal"
)

// spotColumns open both the stock and the index spot tables.
var spotColumns = []column{
	{"代码", "f12", 2, asText},
	{"名称", "f14", 1, asText},
	{"最新价", "f2", 3, asNumber},
	{"涨跌幅", "f3", 32, asNumber},
	{"涨跌额", "f4", 31, asNumber},
	{"成交量", "f5", 6, asNumber},
	{"成交额", "f6", 35, asAmount},
	{"振幅", "f7", 43, asNumber},
	{"最高", "f15", 33, asPrice},
	{"最低", "f16", 34, asPrice},
	{"今开", "f17", 5, asPrice},
	{"昨收", "f18", 4, asNumber},
}

// fetchSpot reads the latest quotes of syms, by code: from Tencent, or
// from East Money when Tencent fails.
func fetchSpot(ctx context.Context, syms []symbol, cols []column) (map[string]record, error) {
	return withFallback("quotes",
		func() (map[string]record, error) { return fetchTencentSpot(ctx, syms, cols) },
		func() (map[string]record, error) { return fetchEMSpot(ctx, syms, cols) })
}

// fetchTencentSpot reads Tencent's quote lines, one per known symbol:
// v_sh600519="1~贵州茅台~600519~1263.00~...";
func fetchTencentSpot(ctx context.Context, syms []symbol, cols []column) (map[string]record, error) {
	names := make([]string, len(syms))
	for i, s := range syms {
		names[i] = s.tencent()
	}
	body, err := fetch(ctx, tcQuoteURL+"/utf8/q="+strings.Join(names, ","), nil, nil)
	if err != nil {
		return nil, err
	}
	need := 0 // fields a line must have
	for _, c := range cols {
		need = max(need, c.tc+1)
	}
	out := map[string]record{}
	parsed := false
	for line := range bytes.Lines(body) {
		_, value, ok := bytes.Cut(line, []byte(`="`))
		if !ok || !bytes.HasPrefix(bytes.TrimSpace(line), []byte("v_")) {
			continue
		}
		parsed = true // v_pv_none_match="1" answers unknown symbols
		value, _, _ = bytes.Cut(value, []byte(`"`))
		fields := strings.Split(string(value), "~")
		if len(fields) < need {
			continue
		}
		r := make(record, len(cols))
		for i, c := range cols {
			r[i] = field{c.name, tencentValue(fields[c.tc], c.conv)}
		}
		out[fields[2]] = r
	}
	if !parsed {
		return nil, errors.New("unexpected Tencent quote response")
	}
	return out, nil
}

func tencentValue(s string, conv conversion) any {
	switch conv {
	case asText:
		return s
	case asPrice:
		if d, err := decimal.NewFromString(s); err == nil && d.IsZero() {
			return nil
		}
	case asAmount:
		parts := strings.Split(s, "/")
		if len(parts) != 3 {
			return nil
		}
		return number(parts[2])
	case asCap:
		return number(scaledText(s, 8))
	}
	return number(s)
}

// fetchEMSpot reads East Money's quotes of syms.
func fetchEMSpot(ctx context.Context, syms []symbol, cols []column) (map[string]record, error) {
	ids := make([]string, len(syms))
	for i, s := range syms {
		ids[i] = s.secid()
	}
	var resp emList
	q := url.Values{
		"fltt":   {"2"},
		"invt":   {"2"},
		"ut":     {emQuoteToken},
		"secids": {strings.Join(ids, ",")},
		"fields": {emFields(cols)},
	}
	if err := fetchEM(ctx, emQuoteURL+"/api/qt/ulist.np/get", q, &resp); err != nil {
		return nil, err
	}
	out := make(map[string]record, len(resp.rows()))
	for _, row := range resp.rows() {
		out[rawString(row["f12"])] = emRecord(row, cols)
	}
	return out, nil
}

// scaledText returns a decimal text times 10^shift in plain notation
// ("15788.53" shifted by 8 is "1578853000000"), "" when s is not a number.
func scaledText(s string, shift int32) string {
	d, err := decimal.NewFromString(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return d.Shift(shift).String()
}
