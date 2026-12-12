package pyth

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

const feedsFixture = `[
 {"id":"aapl-pre","attributes":{"base":"AAPL","quote_currency":"USD","symbol":"Equity.US.AAPL/USD.PRE","display_symbol":"AAPL/USD PRE"}},
 {"id":"aapl","attributes":{"base":"AAPL","quote_currency":"USD","symbol":"Equity.US.AAPL/USD","display_symbol":"AAPL/USD"}},
 {"id":"aapl-eur","attributes":{"base":"AAPL","quote_currency":"EUR","symbol":"Equity.US.AAPL/EUR","display_symbol":"AAPL/EUR"}}]`

func setup(t *testing.T, h http.HandlerFunc) harness {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := hermesURL
	hermesURL = srv.URL
	t.Cleanup(func() { hermesURL = old })
	return harness{t: t, env: tooltest.Env(t)}
}

type harness struct {
	t   *testing.T
	env *tool.Env
}

// call runs tl and decodes its JSON result.
func (c harness) call(tl *tool.Tool, in any) (map[string]any, bool) {
	c.t.Helper()
	text, isErr, err := tooltest.Call(tooltest.Context(c.env), tl, in)
	require.NoError(c.t, err)
	if isErr {
		return map[string]any{"error": text}, true
	}
	var out map[string]any
	require.NoError(c.t, json.Unmarshal([]byte(text), &out), text)
	return out, false
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("pyth")
	require.True(t, ok)
	require.Len(t, ts.Tools, 2)
	assert.Equal(t, "pyth_fetch_price", ts.Tools[0].Name)
	assert.Equal(t, "pyth_fetch_price_feed", ts.Tools[1].Name)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestFetchPriceFeedEquity(t *testing.T) {
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/price_feeds", r.URL.Path)
		assert.Equal(t, "aapl", r.URL.Query().Get("query"))
		assert.Equal(t, "equity", r.URL.Query().Get("asset_type"))
		_, _ = w.Write([]byte(feedsFixture))
	})
	out, isErr := c.call(fetchPriceFeed, map[string]any{"token_symbol": "aapl", "asset_type": "equity"})
	require.False(t, isErr, out)
	assert.Equal(t, map[string]any{"success": true, "priceFeedID": "aapl", "tokenSymbol": "aapl",
		"quoteCurrency": "USD", "feedType": "AAPL/USD"}, out)

	out, _ = c.call(fetchPriceFeed, map[string]any{"token_symbol": "aapl", "quote_currency": "JPY", "asset_type": "equity"})
	assert.Equal(t, map[string]any{"success": false, "error": "No price feed found for aapl/JPY"}, out)
}

func TestFetchPrice(t *testing.T) {
	prices := map[string]string{
		"btc":  `{"price":"6123456789012","expo":-8}`,
		"bonk": `{"price":"1234","expo":-10}`,
		"big":  `{"price":"12","expo":2}`,
	}
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/updates/price/latest", r.URL.Path)
		id := r.URL.Query().Get("ids[]")
		if id == "none" {
			_, _ = w.Write([]byte(`{"binary":{},"parsed":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"binary":{"data":["00"]},"parsed":[{"id":"` + id + `","price":` + prices[id] + `}]}`))
	})
	for id, want := range map[string]string{"btc": "61234.56789012", "bonk": "0.0000001234", "big": "1200"} {
		out, isErr := c.call(fetchPrice, map[string]any{"price_feed_id": id})
		require.False(t, isErr, out)
		assert.Equal(t, want, out["price"], id)
		assert.Equal(t, true, out["success"])
	}
	out, _ := c.call(fetchPrice, map[string]any{"price_feed_id": "none"})
	assert.Equal(t, false, out["success"])
}

func TestHTTPError(t *testing.T) {
	c := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "bad id", http.StatusBadRequest)
	})
	out, isErr := c.call(fetchPrice, map[string]any{"price_feed_id": "x"})
	assert.True(t, isErr)
	assert.Contains(t, out["error"], "error fetching price from Pyth")
	assert.Contains(t, out["error"], "400")
}

func TestFeedBaseFromSymbol(t *testing.T) {
	cases := map[string]string{"Crypto.BTC/USD": "BTC", "Equity.US.AAPL/USD.PRE": "AAPL", "FX.EUR/USD": "EUR"}
	for sym, want := range cases {
		var f feed
		f.Attributes.Symbol = sym
		if got := f.base(); got != want {
			t.Errorf("base(%q) = %q, want %q", sym, got, want)
		}
	}
}
