package dapplooker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

const fixture = `{"success":true,"data":[{
 "token_info":{"name":"aixbt by Virtuals","symbol":"AIXBT","chain":"base","ca":"0xabc","ecosystem":"virtuals","handle":"aixbt_agent"},
 "token_metrics":{"usd_price":0.000123456,"mcap":120000000,"price_change_percentage_24h":-3.5,"circulating_supply":1000,"total_supply":2000},
 "technical_indicators":{"support":0.1,"rsi":55},
 "token_holder_insights":{"total_holder_count":12345,"top_10_holder_balance":50,"top_10_holder_percentage":5},
 "smart_money_insights":{"top_25_holder_buy_24h":3},
 "dev_wallet_insights":{"wallet_address":"0xdev","dev_sold":true,"wallet_balance":null},
 "last_updated_at":"2026-10-10"}]}`

func setup(t *testing.T, h http.HandlerFunc) *tool.Env {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := marketURL
	marketURL = srv.URL
	t.Cleanup(func() { marketURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.DappLooker = "secret-key"
	return env
}

func call(t *testing.T, env *tool.Env, in any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(tooltest.Context(env), tokenData, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("dapplooker")
	require.True(t, ok)
	require.Len(t, ts.Tools, 1)
	assert.Equal(t, "dapplooker_token_data", ts.Tools[0].Name)
	assert.Equal(t, "10", ts.Tools[0].Price.String())
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestTokenData(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "secret-key", q.Get("api_key"))
		assert.Equal(t, "base", q.Get("chain"))
		assert.Equal(t, "aixbt", q.Get("token_tickers"))
		assert.False(t, q.Has("token_addresses"))
		_, _ = w.Write([]byte(fixture))
	})
	text, isErr := call(t, env, map[string]any{"token_tickers": "aixbt"})
	require.False(t, isErr, text)
	for _, want := range []string{
		"# AI Agent Token Market Data",
		"## aixbt by Virtuals (AIXBT)\nChain: base\nEcosystem: virtuals\nContract: 0xabc\nHandle: aixbt_agent\n",
		"Price: $0.000123456\n",
		"Market Cap: $120000000\n",
		"Fully Diluted Value: $Unknown\n",
		"Price Change 24h: -3.5%\n",
		"RSI: 55\n",
		"Total Holders: 12345\n",
		"Top 10 Holders: 50 (5%)\n",
		"Top 25 Holders Buy 24h: 3\n",
		"Developer Wallet: 0xdev\nFresh Wallet: false\nDev Has Sold: true\n",
		"Circulating Supply: 1000\nTotal Supply: 2000\n",
		"Last Updated: 2026-10-10",
	} {
		assert.Contains(t, text, want)
	}
	assert.NotContains(t, text, "Wallet Balance")
	assert.NotContains(t, text, "Wallets Holding 50%")
}

func TestTokenDataDoubleEncoded(t *testing.T) {
	encoded, err := json.Marshal(`{"data":{"token_info":{"name":"Vader","symbol":"VADER"}}}`)
	require.NoError(t, err)
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(encoded)
	})
	text, isErr := call(t, env, map[string]any{"token_addresses": "0x1", "chain": "ethereum"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "## Vader (VADER)")
}

func TestTokenDataNoResults(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
	})
	text, isErr := call(t, env, map[string]any{"token_tickers": "nope"})
	require.False(t, isErr, text)
	assert.Contains(t, text, "No results found for tickers: 'nope' on chain 'base'.")
}

func TestTokenDataShortCircuits(t *testing.T) {
	env := setup(t, func(http.ResponseWriter, *http.Request) {
		t.Error("no request expected")
	})
	text, isErr := call(t, env, map[string]any{"token_tickers": "BTC"})
	assert.False(t, isErr)
	assert.Contains(t, text, "is not an AI agent token")

	text, isErr = call(t, env, map[string]any{})
	assert.True(t, isErr)
	assert.Contains(t, text, "either token_tickers or token_addresses")
}

func TestTokenDataErrors(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad key", http.StatusUnauthorized)
	})
	text, isErr := call(t, env, map[string]any{"token_tickers": "aixbt"})
	assert.True(t, isErr)
	assert.Contains(t, text, "error retrieving token data: upstream returned HTTP 401")

	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	marketURL = srv.URL
	text, isErr = call(t, env, map[string]any{"token_tickers": "aixbt"})
	assert.True(t, isErr)
	assert.NotContains(t, text, "secret-key")
}
