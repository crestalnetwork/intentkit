package token

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/toolsets/internal/moralisapi"
)

// request is what the fake Moralis server saw last.
type request struct {
	Path  string
	Query url.Values
	Key   string
}

// setup starts a fake Moralis API that returns body, or fails with status
// when it is non-zero.
func setup(t *testing.T, status int, body string) (context.Context, *request) {
	seen := &request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Path, seen.Query, seen.Key = r.URL.Path, r.URL.Query(), r.Header.Get("X-API-Key")
		if status != 0 {
			http.Error(w, body, status)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := moralisapi.BaseURL
	moralisapi.BaseURL = srv.URL
	t.Cleanup(func() { moralisapi.BaseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.Moralis = "key1"
	return tooltest.Context(env), seen
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("token")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.True(t, tl.Price.Equal(tool.DefaultPrice), tl.Name)
	}
	assert.ElementsMatch(t, []string{"token_price", "token_erc20_transfers", "token_search", "token_analytics"}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
	assert.Contains(t, tokenSearch.Info().Required, "query")
}

func TestTokenPrice(t *testing.T) {
	ctx, seen := setup(t, 0, `{"usdPrice": 1.0, "tokenSymbol": "USDC"}`)
	text, isErr, err := tooltest.Call(ctx, tokenPrice, map[string]any{"address": "0xa0b8", "include": "percent_change"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, `{"usdPrice":1.0,"tokenSymbol":"USDC"}`, text)
	assert.Equal(t, "/erc20/0xa0b8/price", seen.Path)
	assert.Equal(t, url.Values{"chain": {"eth"}, "include": {"percent_change"}}, seen.Query)
	assert.Equal(t, "key1", seen.Key)
}

func TestERC20Transfers(t *testing.T) {
	ctx, seen := setup(t, 0, `{"result":[]}`)
	text, isErr, err := tooltest.Call(ctx, erc20Transfers, map[string]any{
		"address": "0xabc", "chain": "bsc", "contract_addresses": []string{"0x1", "0x2"}, "to_block": 99,
	})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "/0xabc/erc20/transfers", seen.Path)
	assert.Equal(t, url.Values{
		"chain": {"bsc"}, "limit": {"100"}, "order": {"DESC"}, "contract_addresses": {"0x1", "0x2"}, "to_block": {"99"},
	}, seen.Query)
}

func TestTokenSearch(t *testing.T) {
	ctx, seen := setup(t, 0, `{"result":[{"symbol":"PEPE"}]}`)
	text, isErr, err := tooltest.Call(ctx, tokenSearch, map[string]any{
		"query": "pepe", "chains": []string{"eth", "base"}, "is_verified_contract": true,
	})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"result":[{"symbol":"PEPE"}]}`, text)
	assert.Equal(t, "/tokens/search", seen.Path)
	assert.Equal(t, url.Values{"query": {"pepe"}, "chains": {"eth,base"}, "isVerifiedContract": {"true"}}, seen.Query)
}

func TestTokenSearchRequiresQuery(t *testing.T) {
	ctx, _ := setup(t, 0, `{}`)
	text, isErr, err := tooltest.Call(ctx, tokenSearch, map[string]any{"query": ""})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "query is required")
}

func TestTokenSearchPlanNotice(t *testing.T) {
	ctx, _ := setup(t, http.StatusForbidden, `{"message":"forbidden"}`)
	text, isErr, err := tooltest.Call(ctx, tokenSearch, map[string]any{"query": "pepe"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Moralis API error: 403")
	assert.Contains(t, text, "Business plan")
}

func TestTokenAnalytics(t *testing.T) {
	ctx, seen := setup(t, 0, `{"totalBuyVolume":{"24h":1}}`)
	text, isErr, err := tooltest.Call(ctx, tokenAnalytics, map[string]any{"address": "0xabc", "chain": "polygon"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.Equal(t, "/tokens/0xabc/analytics", seen.Path)
	assert.Equal(t, url.Values{"chain": {"polygon"}}, seen.Query)
}

func TestUpstreamError(t *testing.T) {
	ctx, _ := setup(t, http.StatusNotFound, `{"message":"no pairs"}`)
	text, isErr, err := tooltest.Call(ctx, tokenPrice, map[string]any{"address": "0xabc"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Moralis API error: 404")
	assert.NotContains(t, text, "Business plan")
}
