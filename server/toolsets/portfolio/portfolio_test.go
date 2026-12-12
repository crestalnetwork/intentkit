package portfolio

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

// setup starts a fake Moralis API that echoes a fixed body, or fails with
// status when it is non-zero.
func setup(t *testing.T, status int) (context.Context, *request) {
	seen := &request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Path, seen.Query, seen.Key = r.URL.EscapedPath(), r.URL.Query(), r.Header.Get("X-API-Key")
		if status != 0 {
			http.Error(w, `{"message":"bad address"}`, status)
			return
		}
		_, _ = w.Write([]byte("{\n  \"result\": [ ]\n}"))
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
	ts, ok := tool.Get("portfolio")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.True(t, tl.Price.Equal(tool.DefaultPrice), tl.Name)
	}
	assert.ElementsMatch(t, []string{
		"portfolio_wallet_history", "portfolio_token_balances", "portfolio_wallet_approvals",
		"portfolio_wallet_swaps", "portfolio_wallet_net_worth", "portfolio_wallet_profitability_summary",
		"portfolio_wallet_profitability", "portfolio_wallet_stats", "portfolio_wallet_defi_positions",
		"portfolio_wallet_nfts",
	}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
	info := tokenBalances.Info()
	assert.Contains(t, info.Required, "address")
	assert.NotContains(t, info.Required, "chain")
}

func TestTools(t *testing.T) {
	const addr = "0xabc"
	cases := []struct {
		tool  *tool.Tool
		input map[string]any
		path  string
		query url.Values
	}{
		{walletHistory, map[string]any{"address": addr, "from_block": 5, "include_internal_transactions": false},
			"/wallets/0xabc/history", url.Values{
				"chain": {"base"}, "limit": {"10"}, "order": {"DESC"}, "from_block": {"5"},
				"include_internal_transactions": {"false"},
			}},
		{tokenBalances, map[string]any{"address": addr, "token_addresses": []string{"0x1", "0x2"}, "exclude_spam": false},
			"/wallets/0xabc/tokens", url.Values{
				"chain": {"base"}, "limit": {"10"}, "exclude_spam": {"false"},
				"exclude_unverified_contracts": {"true"}, "token_addresses": {"0x1", "0x2"},
			}},
		{walletApprovals, map[string]any{"address": addr, "chain": "eth", "cursor": "c1"},
			"/wallets/0xabc/approvals", url.Values{"chain": {"eth"}, "limit": {"10"}, "cursor": {"c1"}}},
		{walletSwaps, map[string]any{"address": addr, "from_date": "2026-01-01", "transaction_types": []string{"buy"}},
			"/wallets/0xabc/swaps", url.Values{
				"chain": {"base"}, "limit": {"10"}, "order": {"DESC"}, "fromDate": {"2026-01-01"},
				"transactionTypes": {"buy"},
			}},
		{walletNetWorth, map[string]any{"address": addr, "chains": []string{"eth", "base"}, "max_token_inactivity": 0},
			"/wallets/0xabc/net-worth", url.Values{
				"exclude_spam": {"true"}, "exclude_unverified_contracts": {"true"}, "max_token_inactivity": {"0"},
				"min_pair_side_liquidity_usd": {"1000"}, "chains": {"eth", "base"},
			}},
		{walletProfitabilitySummary, map[string]any{"address": addr, "days": "30"},
			"/wallets/0xabc/profitability/summary", url.Values{"chain": {"base"}, "days": {"30"}}},
		{walletProfitability, map[string]any{"address": addr, "token_addresses": []string{"0x1"}},
			"/wallets/0xabc/profitability", url.Values{"chain": {"base"}, "days": {"all"}, "token_addresses": {"0x1"}}},
		{walletStats, map[string]any{"address": addr},
			"/wallets/0xabc/stats", url.Values{"chain": {"base"}}},
		{walletDefiPositions, map[string]any{"address": addr, "chain": "eth"},
			"/wallets/0xabc/defi/positions", url.Values{"chain": {"eth"}}},
		{walletNFTs, map[string]any{"address": addr, "limit": 3},
			"/0xabc/nft", url.Values{
				"chain": {"base"}, "format": {"decimal"}, "limit": {"3"}, "exclude_spam": {"true"},
				"normalizeMetadata": {"true"}, "media_items": {"false"}, "include_prices": {"false"},
			}},
	}
	for _, c := range cases {
		t.Run(c.tool.Name, func(t *testing.T) {
			ctx, seen := setup(t, 0)
			text, isErr, err := tooltest.Call(ctx, c.tool, c.input)
			require.NoError(t, err)
			require.False(t, isErr, text)
			assert.Equal(t, `{"result":[]}`, text, "response is compacted")
			assert.Equal(t, c.path, seen.Path)
			assert.Equal(t, c.query, seen.Query)
			assert.Equal(t, "key1", seen.Key)
		})
	}
}

func TestEscapesAddress(t *testing.T) {
	ctx, seen := setup(t, 0)
	_, isErr, err := tooltest.Call(ctx, walletStats, map[string]any{"address": "../admin?x=1"})
	require.NoError(t, err)
	require.False(t, isErr)
	assert.Equal(t, "/wallets/..%2Fadmin%3Fx=1/stats", seen.Path)
}

func TestUpstreamError(t *testing.T) {
	ctx, _ := setup(t, http.StatusBadRequest)
	text, isErr, err := tooltest.Call(ctx, walletStats, map[string]any{"address": "0xabc"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "Moralis API error: 400")
	assert.Contains(t, text, "bad address")
}
