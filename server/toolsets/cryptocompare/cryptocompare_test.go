package cryptocompare

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

// routes maps request paths to canned response bodies.
func setup(t *testing.T, routes map[string]string) *tool.Env {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer k", r.Header.Get("Authorization"))
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.CryptoCompare = "k"
	return env
}

func run(t *testing.T, env *tool.Env, tl *tool.Tool, in any, out any) {
	t.Helper()
	text, isErr, err := tooltest.Call(tooltest.Context(env), tl, in)
	require.NoError(t, err)
	require.False(t, isErr, text)
	require.NoError(t, json.Unmarshal([]byte(text), out), text)
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("cryptocompare")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
	}
	assert.ElementsMatch(t, []string{
		"cryptocompare_fetch_news", "cryptocompare_fetch_price", "cryptocompare_fetch_trading_signals",
		"cryptocompare_fetch_top_market_cap", "cryptocompare_fetch_top_exchanges", "cryptocompare_fetch_top_volume",
	}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestFetchNews(t *testing.T) {
	long := strings.Repeat("x", 2000)
	env := setup(t, map[string]string{"/data/v2/news/": `{"Type":100,"Data":[
		{"id":"42","published_on":1700000000,"title":"BTC up","url":"https://n","body":"` + long + `",
		 "tags":"BTC","categories":"BTC","source":"coindesk","source_info":{"img":"https://img"}},
		{"id":43,"published_on":1700000001,"title":"t2","url":"u","body":"b","source":"s"}]}`})
	var out []map[string]any
	run(t, env, fetchNews, map[string]any{"token": "btc"}, &out)
	require.Len(t, out, 2)
	assert.Equal(t, "42", out[0]["id"])
	assert.Equal(t, "43", out[1]["id"])
	assert.LessOrEqual(t, len(out[0]["body"].(string)), maxBodyBytes+3)
	assert.NotContains(t, out[0], "source_info")
}

func TestFetchPrice(t *testing.T) {
	env := setup(t, map[string]string{"/data/price": `{"USD":65000.5,"EUR":60000}`})
	var out []price
	run(t, env, fetchPrice, map[string]any{"from_symbol": "btc", "to_symbols": []string{"usd", "eur", "jpy"}}, &out)
	assert.Equal(t, []price{{"BTC", "USD", 65000.5}, {"BTC", "EUR", 60000}}, out)
}

func TestFetchTradingSignals(t *testing.T) {
	env := setup(t, map[string]string{"/data/tradingsignals/intotheblock/latest": `{"Response":"Success","Data":{
		"id":7605,"time":1700000000,"symbol":"BTC",
		"inOutVar":{"sentiment":"bullish","score":0.7,"description":"in/out"},
		"addressesNetGrowth":{"sentiment":"bearish","score":0.2}}}`})
	var out []signal
	run(t, env, fetchTradingSignals, map[string]any{"from_symbol": "btc"}, &out)
	require.Len(t, out, 2)
	assert.Equal(t, signal{Symbol: "BTC", Indicator: "addressesNetGrowth", Value: 0.2, Signal: "bearish"}, out[0])
	assert.Equal(t, "in/out", out[1].Description)
}

const topFixture = `{"Data":[{"CoinInfo":{"Id":"1182","Name":"BTC","FullName":"Bitcoin"},
	"RAW":{"EUR":{"MKTCAP":1.2e12,"VOLUME24HOUR":3000,"PRICE":60000,"CHANGEPCT24HOUR":1.5}}}]}`

func TestFetchTopLists(t *testing.T) {
	env := setup(t, map[string]string{"/data/top/mktcapfull": topFixture, "/data/top/totalvolfull": topFixture})
	for _, tl := range []*tool.Tool{fetchTopMarketCap, fetchTopVolume} {
		var out []currency
		run(t, env, tl, map[string]any{"to_symbol": "eur"}, &out)
		require.Len(t, out, 1, tl.Name)
		assert.Equal(t, currency{ID: "1182", Name: "BTC", Symbol: "BTC", FullName: "Bitcoin",
			MarketCap: 1.2e12, Volume24h: 3000, Price: 60000, Change24h: 1.5}, out[0])
	}
}

func TestFetchTopExchanges(t *testing.T) {
	env := setup(t, map[string]string{"/data/top/exchanges": `{"Response":"Success","Data":[
		{"exchange":"Coinbase","volume24h":10,"volume24hTo":650000},
		{"exchange":"Kraken","volume24h":5,"volume24hTo":325000}]}`})
	var out []exchange
	run(t, env, fetchTopExchanges, map[string]any{"from_symbol": "btc", "limit": 1}, &out)
	assert.Equal(t, []exchange{{"Coinbase", "BTC", "USD", 10, 650000}}, out)
}

func TestAPIErrors(t *testing.T) {
	env := setup(t, map[string]string{"/data/price": `{"Response": "Error", "Message": "fsym is a required param."}`})
	ctx := tooltest.Context(env)
	text, isErr, err := tooltest.Call(ctx, fetchPrice, map[string]any{"from_symbol": "", "to_symbols": []string{"USD"}})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "fsym is a required param.")

	text, isErr, err = tooltest.Call(ctx, fetchNews, map[string]any{"token": "BTC"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to fetch news: upstream returned HTTP 404")
}
