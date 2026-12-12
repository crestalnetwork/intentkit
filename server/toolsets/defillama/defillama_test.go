package defillama

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// upstream is a fake DeFi Llama serving fixed bodies by ServeMux pattern
// and recording every request.
type upstream struct {
	mu       sync.Mutex
	requests []*url.URL
}

func (u *upstream) hits(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, r := range u.requests {
		if r.Path == path {
			n++
		}
	}
	return n
}

func (u *upstream) last(prefix string) *url.URL {
	u.mu.Lock()
	defer u.mu.Unlock()
	for i := len(u.requests) - 1; i >= 0; i-- {
		if strings.HasPrefix(u.requests[i].Path, prefix) {
			return u.requests[i]
		}
	}
	return nil
}

func setup(t *testing.T, routes map[string]string) (*upstream, context.Context) {
	t.Helper()
	up := &upstream{}
	mux := http.NewServeMux()
	for pattern, body := range routes {
		// A "400|" prefix sets the status code.
		code := http.StatusOK
		if status, rest, ok := strings.Cut(body, "|"); ok && len(status) == 3 {
			code, _ = strconv.Atoi(status)
			body = rest
		}
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.mu.Lock()
		up.requests = append(up.requests, r.URL)
		up.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	oldAPI, oldCoins, oldStable, oldYields := apiBaseURL, coinsBaseURL, stablecoinsBaseURL, yieldsBaseURL
	apiBaseURL, coinsBaseURL = srv.URL+"/api", srv.URL+"/coins"
	stablecoinsBaseURL, yieldsBaseURL = srv.URL+"/stablecoins", srv.URL+"/yields"
	cache = newResponseCache()
	t.Cleanup(func() {
		apiBaseURL, coinsBaseURL, stablecoinsBaseURL, yieldsBaseURL = oldAPI, oldCoins, oldStable, oldYields
		cache = newResponseCache()
	})
	return up, tooltest.Context(tooltest.Env(t))
}

// call runs a tool that must succeed and decodes its JSON result.
func call(t *testing.T, ctx context.Context, tl *tool.Tool, in any) map[string]any {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	require.False(t, isErr, text)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out), text)
	return out
}

func tvlSeries(n int) string {
	pts := make([]string, n)
	for i := range pts {
		pts[i] = fmt.Sprintf(`{"date":%d,"tvl":%d}`, i+1, (i+1)*10)
	}
	return "[" + strings.Join(pts, ",") + "]"
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("defillama")
	require.True(t, ok)
	assert.Equal(t, "DeFiLlama", ts.Title)
	assert.True(t, ts.Web3)
	assert.Equal(t, "defillama.jpeg", ts.Icon)
	assert.NotEmpty(t, ts.IconData)
	assert.Nil(t, ts.Available)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.True(t, tl.Parallel, tl.Name)
		assert.False(t, tl.TeamOnly, tl.Name)
		assert.True(t, tl.Price.Equal(tool.DefaultPrice), tl.Name)
		assert.Contains(t, tl.Info().Required, tool.DisplayMessageArg)
	}
	assert.Equal(t, []string{
		"defillama_fetch_protocols", "defillama_fetch_protocol", "defillama_fetch_total_historical_tvl",
		"defillama_fetch_chain_historical_tvl", "defillama_fetch_protocol_tvl", "defillama_fetch_chains",
		"defillama_fetch_current_prices", "defillama_fetch_historical_prices",
		"defillama_fetch_batch_historical_prices", "defillama_fetch_price_chart",
		"defillama_fetch_price_percentage", "defillama_fetch_first_price", "defillama_fetch_block",
		"defillama_fetch_stablecoins", "defillama_fetch_stablecoin_charts", "defillama_fetch_stablecoin_chains",
		"defillama_fetch_stablecoin_prices", "defillama_fetch_pools", "defillama_fetch_pool_chart",
		"defillama_fetch_dex_overview", "defillama_fetch_dex_summary", "defillama_fetch_options_overview",
		"defillama_fetch_fees_overview",
	}, names)
	charts := fetchStablecoinCharts.Info()
	assert.Contains(t, charts.Required, "stablecoin_id")
	assert.NotContains(t, charts.Required, "chain")
	// The free-form map input must not become a "*" property.
	batch, err := json.Marshal(fetchBatchHistoricalPrices.Info().Parameters)
	require.NoError(t, err)
	assert.NotContains(t, string(batch), `"*"`)
}

func TestFetchProtocols(t *testing.T) {
	_, ctx := setup(t, map[string]string{"/api/protocols": `[
		{"id":"1","name":"Small","slug":"small","symbol":"S","tvl":10,"logo":"x","chainTvls":{"Ethereum":10}},
		{"id":"2","name":"Big","slug":"big","symbol":"B","category":"Dexs","chains":["Ethereum"],"tvl":1000,
		 "hallmarks":[[1,"x"]],"tokenBreakdowns":{"a":1}},
		{"id":"3","name":"NoTVL","slug":"none","tvl":null}]`})
	out := call(t, ctx, fetchProtocols, map[string]any{})
	assert.EqualValues(t, 3, out["total"])
	protocols := out["protocols"].([]any)
	require.Len(t, protocols, 3)
	first := protocols[0].(map[string]any)
	assert.Equal(t, "big", first["slug"])
	assert.NotContains(t, first, "hallmarks")
	assert.NotContains(t, protocols[1].(map[string]any), "logo")
}

func TestFetchProtocol(t *testing.T) {
	up, ctx := setup(t, map[string]string{
		"/api/protocol/aave": `{"id":"1","name":"Aave","symbol":5,"chains":["Ethereum"],
			"currentChainTvls":{"Ethereum":5},"chainTvls":{"Ethereum":{"tvl":[],"tokens":[]}},"tokens":[{"date":1}],
			"tvl":[{"date":1,"totalLiquidityUSD":1},{"date":2,"totalLiquidityUSD":2}],
			"hallmarks":[[1600000000,"Launch"],[[1,2],"Range"]],"raises":[{"round":"Seed","amount":1}],
			"mcap":7}`,
		"/api/protocol/missing": `400|Protocol is not in our database`,
	})
	out := call(t, ctx, fetchProtocol, map[string]any{"protocol": "aave"})
	p := out["protocol"].(map[string]any)
	assert.Equal(t, "Aave", p["name"])
	assert.EqualValues(t, 2, p["current_tvl"])
	assert.Len(t, p["hallmarks"], 2)
	assert.Len(t, p["raises"], 1)
	assert.NotContains(t, p, "tokens")
	assert.NotContains(t, p, "chainTvls")
	assert.NotContains(t, p, "symbol", "a mistyped field is dropped, not fatal")
	assert.EqualValues(t, 7, p["mcap"])
	assert.EqualValues(t, 2, p["tvl"].(map[string]any)["total_points"])

	// Upstream failures are reported and not cached.
	for range 2 {
		text, isErr, err := tooltest.Call(ctx, fetchProtocol, map[string]any{"protocol": "missing"})
		require.NoError(t, err)
		assert.True(t, isErr)
		assert.Contains(t, text, "HTTP 400")
		assert.Contains(t, text, "not in our database")
	}
	assert.Equal(t, 2, up.hits("/api/protocol/missing"))
}

func TestHistoricalTVL(t *testing.T) {
	_, ctx := setup(t, map[string]string{
		"/api/v2/historicalChainTvl":          tvlSeries(300),
		"/api/v2/historicalChainTvl/ethereum": tvlSeries(3),
	})
	out := call(t, ctx, fetchTotalHistoricalTVL, map[string]any{})
	assert.EqualValues(t, 300, out["total_points"])
	data := out["data"].([]any)
	assert.LessOrEqual(t, len(data), recentPoints+olderPoints)
	assert.EqualValues(t, 300, data[len(data)-1].(map[string]any)["date"])
	assert.NotEmpty(t, out["note"])

	out = call(t, ctx, fetchChainHistoricalTVL, map[string]any{"chain": "ETH"})
	assert.Equal(t, "ethereum", out["chain"])
	assert.Len(t, out["data"], 3)
	assert.NotContains(t, out, "note")

	text, isErr, err := tooltest.Call(ctx, fetchChainHistoricalTVL, map[string]any{"chain": "narnia"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "invalid chain: narnia")
}

func TestFetchProtocolTVL(t *testing.T) {
	up, ctx := setup(t, map[string]string{"/api/tvl/aave-v3": `123.5`})
	out := call(t, ctx, fetchProtocolTVL, map[string]any{"protocol": "Aave V3"})
	assert.Equal(t, map[string]any{"protocol": "aave-v3", "tvl": 123.5}, out)
	assert.Equal(t, 1, up.hits("/api/tvl/aave-v3"))
}

func TestFetchChains(t *testing.T) {
	up, ctx := setup(t, map[string]string{"/api/v2/chains": `[
		{"name":"Solana","tvl":50,"chainId":"solana-x","tokenSymbol":"SOL"},
		{"name":"Zero","tvl":0},
		{"name":"Ethereum","tvl":100,"tokenSymbol":"ETH","chainId":1,"cmcId":"1027","gecko_id":"ethereum"}]`})
	out := call(t, ctx, fetchChains, map[string]any{})
	assert.EqualValues(t, 150, out["total_tvl"])
	assert.EqualValues(t, 3, out["total_chains"])
	chains := out["chains"].([]any)
	require.Len(t, chains, 2)
	assert.Equal(t, "Ethereum", chains[0].(map[string]any)["name"])
	assert.NotContains(t, chains[0], "cmcId")

	// A second call is served from the shared cache.
	call(t, ctx, fetchChains, map[string]any{})
	assert.Equal(t, 1, up.hits("/api/v2/chains"))
}

func TestCoins(t *testing.T) {
	up, ctx := setup(t, map[string]string{
		"/coins/prices/current/{coins}":         `{"coins":{"coingecko:bitcoin":{"price":1,"symbol":"BTC","timestamp":1,"confidence":0.99}}}`,
		"/coins/prices/historical/{ts}/{coins}": `{"coins":{"coingecko:bitcoin":{"price":2,"symbol":"BTC","timestamp":1}}}`,
		"/coins/batchHistorical":                `{"coins":{"coingecko:bitcoin":{"symbol":"BTC","prices":[{"timestamp":1,"price":3,"confidence":1}]}}}`,
		"/coins/chart/{coins}":                  `{"coins":{"coingecko:bitcoin":{"symbol":"BTC","confidence":1,"prices":[{"timestamp":1,"price":4}]}}}`,
		"/coins/percentage/{coins}":             `{"coins":{"coingecko:bitcoin":1.5}}`,
		"/coins/prices/first/{coins}":           `{"coins":{"coingecko:bitcoin":{"symbol":"BTC","price":135.3,"timestamp":1367107200}}}`,
		"/coins/block/{chain}/{ts}":             `{"height":123,"timestamp":456}`,
	})
	coins := map[string]any{"coins": []string{"coingecko:bitcoin", "ethereum:0xabc"}}

	out := call(t, ctx, fetchCurrentPrices, coins)
	assert.Contains(t, out["coins"], "coingecko:bitcoin")
	u := up.last("/coins/prices/current/")
	assert.Equal(t, "/coins/prices/current/coingecko:bitcoin,ethereum:0xabc", u.Path)
	assert.Equal(t, "4h", u.Query().Get("searchWidth"))

	out = call(t, ctx, fetchHistoricalPrices, map[string]any{"timestamp": 1700000000, "coins": []string{"coingecko:bitcoin"}})
	assert.Contains(t, out["coins"], "coingecko:bitcoin")
	assert.Equal(t, "/coins/prices/historical/1700000000/coingecko:bitcoin", up.last("/coins/prices/historical/").Path)

	out = call(t, ctx, fetchBatchHistoricalPrices, map[string]any{
		"coins_timestamps": map[string][]int64{"coingecko:bitcoin": {1, 2}}})
	assert.Contains(t, out["coins"], "coingecko:bitcoin")
	q := up.last("/coins/batchHistorical").Query()
	assert.JSONEq(t, `{"coingecko:bitcoin":[1,2]}`, q.Get("coins"))
	assert.Equal(t, "600", q.Get("searchWidth"))

	call(t, ctx, fetchPriceChart, coins)
	q = up.last("/coins/chart/").Query()
	assert.Equal(t, "12", q.Get("span"))
	assert.Equal(t, "2h", q.Get("period"))
	assert.NotEmpty(t, q.Get("start"))

	out = call(t, ctx, fetchPricePercentage, coins)
	assert.Equal(t, map[string]any{"coingecko:bitcoin": 1.5}, out["coins"])
	assert.Equal(t, "false", up.last("/coins/percentage/").Query().Get("lookForward"))

	out = call(t, ctx, fetchFirstPrice, coins)
	assert.Contains(t, out["coins"], "coingecko:bitcoin")

	out = call(t, ctx, fetchBlock, map[string]any{"chain": "ETH"})
	assert.Equal(t, map[string]any{"chain": "ethereum", "height": 123.0, "timestamp": 456.0}, out)
	assert.True(t, strings.HasPrefix(up.last("/coins/block/").Path, "/coins/block/ethereum/"))
}

func TestCoinsInputErrors(t *testing.T) {
	up, ctx := setup(t, nil)
	for _, c := range []struct {
		tool *tool.Tool
		in   any
		want string
	}{
		{fetchCurrentPrices, map[string]any{"coins": []string{}}, "at least one token ID"},
		{fetchBatchHistoricalPrices, map[string]any{"coins_timestamps": map[string]any{}}, "at least one token ID"},
		{fetchBatchHistoricalPrices, map[string]any{"coins_timestamps": "bitcoin"}, "validation error"},
		{fetchBlock, map[string]any{"chain": "narnia"}, "invalid chain: narnia"},
	} {
		text, isErr, err := tooltest.Call(ctx, c.tool, c.in)
		require.NoError(t, err)
		assert.True(t, isErr, c.tool.Name)
		assert.Contains(t, text, c.want, c.tool.Name)
	}
	assert.Empty(t, up.requests)
}

func TestStablecoins(t *testing.T) {
	up, ctx := setup(t, map[string]string{
		"/stablecoins/stablecoins": `{"peggedAssets":[
			{"id":"2","name":"Small","symbol":"S","circulating":{"peggedUSD":10},"price":1,
			 "chains":["a","b","c","d","e","f","g","h","i","j","k","l"]},
			{"id":"1","name":"Tether","symbol":"USDT","circulating":{"peggedUSD":1000},"price":1,
			 "chains":["Tron","Ethereum"],"chainCirculating":{"Tron":{"current":{"peggedUSD":600}}}},
			{"id":"3","name":"Euro","symbol":"EURC","pegType":"peggedEUR","circulating":{"peggedEUR":500},"price":1.1}],
			"chains":[]}`,
		"/stablecoins/stablecoincharts/{chain}": `[{"date":"1","totalCirculating":{"peggedUSD":1},
			"totalCirculatingUSD":{"peggedUSD":1},"totalUnreleased":{"peggedUSD":9}}]`,
		"/stablecoins/stablecoinchains": `[{"name":"A","totalCirculatingUSD":{"peggedUSD":1}},
			{"name":"B","gecko_id":"b","tokenSymbol":"B","totalCirculatingUSD":{"peggedUSD":5,"peggedEUR":1}}]`,
		"/stablecoins/stablecoinprices": `[{"date":1,"prices":{"a":1}},{"date":2,"prices":{"a":0.99,"b":1.01}}]`,
	})

	out := call(t, ctx, fetchStablecoins, map[string]any{})
	assert.Equal(t, "true", up.last("/stablecoins/stablecoins").Query().Get("includePrices"))
	assets := out["peggedAssets"].([]any)
	require.Len(t, assets, 3)
	var order []any
	for _, a := range assets {
		order = append(order, a.(map[string]any)["name"])
	}
	assert.Equal(t, []any{"Tether", "Euro", "Small"}, order)
	assert.NotContains(t, assets[0], "chainCirculating")
	small := assets[2].(map[string]any)
	assert.EqualValues(t, 12, small["chain_count"])
	assert.Len(t, small["chains"], maxStablecoinChains)

	out = call(t, ctx, fetchStablecoinCharts, map[string]any{"stablecoin_id": "1"})
	assert.NotContains(t, out, "chain")
	u := up.last("/stablecoins/stablecoincharts/")
	assert.Equal(t, "/stablecoins/stablecoincharts/all", u.Path)
	assert.Equal(t, "1", u.Query().Get("stablecoin"))
	point := out["data"].([]any)[0].(map[string]any)
	assert.EqualValues(t, 1, point["date"])
	assert.NotContains(t, point, "totalUnreleased")

	out = call(t, ctx, fetchStablecoinCharts, map[string]any{"stablecoin_id": "1", "chain": "eth"})
	assert.Equal(t, "ethereum", out["chain"])
	assert.Equal(t, "/stablecoins/stablecoincharts/ethereum", up.last("/stablecoins/stablecoincharts/").Path)

	out = call(t, ctx, fetchStablecoinChains, map[string]any{})
	assert.Equal(t, "B", out["chains"].([]any)[0].(map[string]any)["name"])

	out = call(t, ctx, fetchStablecoinPrices, map[string]any{})
	data := out["data"].([]any)
	require.Len(t, data, 1)
	assert.EqualValues(t, 2, data[0].(map[string]any)["date"])
}

func TestYields(t *testing.T) {
	up, ctx := setup(t, map[string]string{
		"/yields/pools": `{"status":"success","data":[
			{"pool":"p1","chain":"Ethereum","project":"lido","symbol":"STETH","tvlUsd":10,"apy":3,
			 "rewardTokens":["0x1"],"underlyingTokens":["0x2"],"mu":1},
			{"pool":"p2","chain":"Base","project":"aave","symbol":"USDC","tvlUsd":100,"apy":5,"stablecoin":true,
			 "predictions":{"predictedClass":"Stable/Up"}}]}`,
		"/yields/chart/{id}": `{"status":"success","data":[
			{"timestamp":"2024-01-01T00:00:00.000Z","tvlUsd":1,"apy":2,"apyReward":null}]}`,
	})
	out := call(t, ctx, fetchPools, map[string]any{})
	assert.Equal(t, "success", out["status"])
	assert.EqualValues(t, 2, out["total"])
	pools := out["data"].([]any)
	assert.Equal(t, "p2", pools[0].(map[string]any)["pool"])
	assert.NotContains(t, pools[1], "rewardTokens")

	out = call(t, ctx, fetchPoolChart, map[string]any{"pool_id": "747c1d2a"})
	assert.Equal(t, "/yields/chart/747c1d2a", up.last("/yields/chart/").Path)
	point := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, map[string]any{"timestamp": "2024-01-01T00:00:00.000Z", "tvlUsd": 1.0, "apy": 2.0}, point)
}

func TestOverviewsAndSummary(t *testing.T) {
	overviewBody := `{"total24h":10,"change_1d":1,"allChains":["Ethereum"],"totalDataChart":[],
		"protocols":[{"name":"a","total24h":1,"breakdown24h":{"Ethereum":{"a":1}},"methodology":"text","logo":"x"},
		{"name":"b","total24h":5,"methodology":{"Fees":"y"}},{"name":"c","total24h":null}]}`
	up, ctx := setup(t, map[string]string{
		"/api/overview/dexs":    overviewBody,
		"/api/overview/options": overviewBody,
		"/api/overview/fees":    overviewBody,
		"/api/summary/dexs/uniswap": `{"id":"parent#uniswap","name":"Uniswap","displayName":"Uniswap",
			"childProtocols":[{"name":"Uniswap V2"},{"name":"Uniswap V3"}],"methodology":null,
			"chainBreakdown":{"Ethereum":{}},"total24h":5,"logo":"x"}`,
	})
	for _, c := range []struct {
		tool           *tool.Tool
		kind, dataType string
	}{
		{fetchDexOverview, "dexs", "dailyVolume"},
		{fetchOptionsOverview, "options", "dailyPremiumVolume"},
		{fetchFeesOverview, "fees", "dailyFees"},
	} {
		tl := c.tool
		out := call(t, ctx, tl, map[string]any{})
		assert.EqualValues(t, 10, out["total24h"], tl.Name)
		assert.EqualValues(t, 3, out["total_protocols"], tl.Name)
		protocols := out["protocols"].([]any)
		first := protocols[0].(map[string]any)
		assert.Equal(t, "b", first["name"], tl.Name)
		assert.NotContains(t, first, "methodology")
		assert.NotContains(t, protocols[1], "breakdown24h")
		q := up.last("/api/overview/" + c.kind).Query()
		assert.Equal(t, c.dataType, q.Get("dataType"), tl.Name)
		assert.Equal(t, "true", q.Get("excludeTotalDataChart"))
	}

	out := call(t, ctx, fetchDexSummary, map[string]any{"protocol": " Uniswap "})
	assert.Equal(t, "Uniswap", out["name"])
	assert.Equal(t, []any{"Uniswap V2", "Uniswap V3"}, out["childProtocols"])
	assert.NotContains(t, out, "methodology")
	assert.NotContains(t, out, "chainBreakdown")
	assert.NotContains(t, out, "logo")
	assert.Equal(t, "dailyVolume", up.last("/api/summary/dexs/").Query().Get("dataType"))
}

func TestShapeChangeFails(t *testing.T) {
	_, ctx := setup(t, map[string]string{"/api/overview/dexs": `{"total24h":1,"protocols":{"a":{"name":"a"}}}`})
	text, isErr, err := tooltest.Call(ctx, fetchDexOverview, map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "decode DeFi Llama response")
}

func TestSharedFetchDedupes(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		<-release
		_, _ = w.Write([]byte(`{"status":"success","data":[]}`))
	}))
	t.Cleanup(srv.Close)
	old := yieldsBaseURL
	yieldsBaseURL = srv.URL
	cache = newResponseCache()
	t.Cleanup(func() { yieldsBaseURL = old; cache = newResponseCache() })
	ctx := tooltest.Context(tooltest.Env(t))

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			text, isErr, err := tooltest.Call(ctx, fetchPools, map[string]any{})
			assert.NoError(t, err)
			assert.False(t, isErr, text)
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	assert.EqualValues(t, 1, hits.Load())
}

func TestResponseCache(t *testing.T) {
	c := newResponseCache()
	ctx := context.Background()
	loads := 0
	load := func(context.Context) (tool.Result, error) { loads++; return tool.Text(fmt.Sprint(loads)), nil }

	v, err := c.get(ctx, "k", load)
	require.NoError(t, err)
	assert.Equal(t, "1", v.Text)
	v, _ = c.get(ctx, "k", load)
	assert.Equal(t, "1", v.Text)

	c.mu.Lock()
	c.entries["k"].expires = time.Now().Add(-time.Second)
	c.mu.Unlock()
	v, _ = c.get(ctx, "k", load)
	assert.Equal(t, "2", v.Text, "expired entries are refetched")

	for i := range cacheSize + 10 {
		_, _ = c.get(ctx, fmt.Sprint("key", i), load)
	}
	assert.LessOrEqual(t, len(c.entries), cacheSize)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = c.get(cancelled, "slow", func(context.Context) (tool.Result, error) {
		time.Sleep(20 * time.Millisecond)
		return tool.Text("late"), nil
	})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestSampleHistory(t *testing.T) {
	short := make([]int, recentPoints+olderPoints)
	h := sampleHistory(short)
	assert.Len(t, h.Data, len(short))
	assert.Empty(t, h.Note)

	long := make([]int, 1000)
	for i := range long {
		long[i] = i
	}
	h = sampleHistory(long)
	assert.Equal(t, 1000, h.TotalPoints)
	assert.LessOrEqual(t, len(h.Data), recentPoints+olderPoints)
	assert.Equal(t, long[len(long)-recentPoints:], h.Data[len(h.Data)-recentPoints:])
	assert.Equal(t, len(long)-recentPoints-1, h.Data[len(h.Data)-recentPoints-1], "last older point kept")
	assert.NotEmpty(t, h.Note)
}

func TestChainOf(t *testing.T) {
	for in, want := range map[string]string{
		"Ethereum": "ethereum", " ETH ": "ethereum", "zkSync": "zksync_era", "op": "op_mainnet",
		// Chain identifiers win over another chain's alias; shared aliases go
		// to the first chain listed.
		"boba": "boba", "bifrost": "bifrost", "sx": "sx_rollup",
	} {
		got, err := chainOf(in)
		assert.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	_, err := chainOf("narnia")
	assert.EqualError(t, err, "invalid chain: narnia")
}
