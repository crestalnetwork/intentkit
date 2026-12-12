package jupiter

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

func setup(t *testing.T, h http.HandlerFunc) *tool.Env {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	oldQuote, oldPrice := quoteURL, priceURL
	quoteURL, priceURL = srv.URL+"/swap/v1", srv.URL+"/price/v3"
	t.Cleanup(func() { quoteURL, priceURL = oldQuote, oldPrice })
	return tooltest.Env(t)
}

func run(t *testing.T, env *tool.Env, tl *tool.Tool, in any) (string, bool) {
	t.Helper()
	text, isErr, err := tooltest.Call(tooltest.Context(env), tl, in)
	require.NoError(t, err)
	return text, isErr
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("jupiter")
	require.True(t, ok)
	require.Len(t, ts.Tools, 2)
	assert.Equal(t, "jupiter_get_price", ts.Tools[0].Name)
	assert.Equal(t, "jupiter_get_quote", ts.Tools[1].Name)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestGetPrice(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/price/v3", r.URL.Path)
		assert.Equal(t, solMint+","+commonTokens["BONK"]+",Mint1111111111111111111111111111111111111111,Gone", r.URL.Query().Get("ids"))
		_, _ = w.Write([]byte(`{
			"` + solMint + `":{"usdPrice":1234.567,"decimals":9},
			"` + commonTokens["BONK"] + `":{"usdPrice":0.00001168},
			"Mint1111111111111111111111111111111111111111":{"usdPrice":null}}`))
	})
	text, isErr := run(t, env, getPrice, map[string]any{"ids": "sol, bonk,Mint1111111111111111111111111111111111111111,Gone"})
	require.False(t, isErr, text)
	assert.Equal(t, "| Token | Price (USD) |\n| :--- | :--- |\n"+
		"| **SOL** | $1,234.57 |\n"+
		"| **BONK** | $0.00001168 |\n"+
		"| `Mint...1111` | *Not Found* |", text)
}

func TestGetPriceWrappedAndEmpty(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ids") == "nothing" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"` + commonTokens["JUP"] + `":{"usdPrice":"0.5"}}}`))
	})
	text, _ := run(t, env, getPrice, map[string]any{"ids": "JUP"})
	assert.Contains(t, text, "| **JUP** | $0.5 |")
	text, isErr := run(t, env, getPrice, map[string]any{"ids": "nothing"})
	assert.False(t, isErr)
	assert.Equal(t, "No valid price data returned for nothing.", text)
	text, isErr = run(t, env, getPrice, map[string]any{"ids": " , "})
	assert.True(t, isErr)
	assert.Contains(t, text, "at least one token")
}

func TestGetQuote(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/swap/v1/quote", r.URL.Path)
		q := r.URL.Query()
		assert.Equal(t, solMint, q.Get("inputMint"))
		assert.Equal(t, "Other1111", q.Get("outputMint"))
		assert.Equal(t, "1000000000", q.Get("amount"))
		assert.Equal(t, "50", q.Get("slippageBps"))
		_, _ = w.Write([]byte(`{"inAmount":"1000000000","outAmount":"135271877","priceImpactPct":"0.01","routePlan":[]}`))
	})
	text, isErr := run(t, env, getQuote, map[string]any{"input_mint": "SOL", "output_mint": "Other1111", "amount": 1000000000})
	require.False(t, isErr, text)
	assert.Equal(t, "### 🪐 Jupiter Swap Quote\n\n"+
		"- **Swap**: 1,000,000,000 **SOL** ➡️ 135,271,877 **`Othe...`**\n"+
		"- **Price Impact**: `0.01%`\n"+
		"- **Slippage**: 0.5%\n"+
		"\n> *Note: This is a quote only. No transaction was signed.*", text)
}

func TestGetQuoteErrors(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"Could not find any route"}`, http.StatusBadRequest)
	})
	text, isErr := run(t, env, getQuote, map[string]any{"input_mint": "SOL", "output_mint": "USDC", "amount": 1})
	assert.True(t, isErr)
	assert.Contains(t, text, "error fetching quote")
	assert.Contains(t, text, "Could not find any route")

	text, isErr = run(t, env, getQuote, map[string]any{"input_mint": "SOL", "output_mint": "USDC", "amount": 0})
	assert.True(t, isErr)
	assert.Contains(t, text, "amount must be a positive")
}

func TestGroupDigits(t *testing.T) {
	for in, want := range map[string]string{"0": "0", "999": "999", "1000": "1,000", "-1234567": "-1,234,567", "abc": "abc"} {
		assert.Equal(t, want, groupDigits(in), in)
	}
}

func TestGetQuoteZeroSlippage(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "0", r.URL.Query().Get("slippageBps"))
		_, _ = w.Write([]byte(`{"inAmount":"5","outAmount":"7","priceImpactPct":0.5}`))
	})
	text, isErr := run(t, env, getQuote, map[string]any{"input_mint": "SOL", "output_mint": "USDC", "amount": 5, "slippage_bps": 0})
	require.False(t, isErr, text)
	assert.Contains(t, text, "- **Swap**: 5 **SOL** ➡️ 7 **USDC**\n- **Price Impact**: `0.5%`\n- **Slippage**: 0%\n")
}
