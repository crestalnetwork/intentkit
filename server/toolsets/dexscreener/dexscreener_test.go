package dexscreener

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
)

func pairJSON(addr, base, baseAddr, quoteAddr string, liq, vol24, vol1h float64) string {
	return fmt.Sprintf(`{"chainId":"solana","dexId":"raydium","pairAddress":%q,
		"baseToken":{"address":%q,"name":%q,"symbol":%q},"quoteToken":{"address":%q,"symbol":"SOL"},
		"priceUsd":"1.5","liquidity":{"usd":%v},"volume":{"h24":%v,"h1":%v},
		"info":{"imageUrl":"https://img","header":"https://hdr","websites":[{"label":"Website","url":"https://w"}]},
		"boosts":{"active":1}}`, addr, baseAddr, base, base, quoteAddr, liq, vol24, vol1h)
}

var (
	p1 = pairJSON("0xp1", "WIF", "0xaaa", "0xsol", 100, 10, 50)
	p2 = pairJSON("0xp2", "WIFI", "0xbbb", "0xsol", 500, 5, 1)
	p3 = pairJSON("0xp3", "wif", "0xccc", "0xsol", 300, 30, 2)
	// A mistyped field must not fail the whole response.
	p4 = `{"pairAddress":"0xp4","baseToken":{"symbol":"WIF"},"fdv":"oops"}`
)

type fake struct {
	mu   sync.Mutex
	urls []string
}

func (f *fake) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.urls[len(f.urls)-1]
}

func setup(t *testing.T, routes map[string]string) (*fake, context.Context) {
	t.Helper()
	f := &fake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.urls = append(f.urls, r.URL.RequestURI())
		f.mu.Unlock()
		body, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	return f, tooltest.Context(tooltest.Env(t))
}

func call(t *testing.T, ctx context.Context, tl *tool.Tool, in any) map[string]any {
	t.Helper()
	text, isErr, err := tooltest.Call(ctx, tl, in)
	require.NoError(t, err)
	require.False(t, isErr, text)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out), text)
	return out
}

func addresses(out map[string]any, key string) []string {
	var got []string
	for _, p := range out[key].([]any) {
		got = append(got, p.(map[string]any)["pairAddress"].(string))
	}
	return got
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("dexscreener")
	require.True(t, ok)
	assert.Equal(t, "Dexscreener", ts.Title)
	assert.True(t, ts.Web3)
	assert.Equal(t, "dexscreener.png", ts.Icon)
	assert.NotEmpty(t, ts.IconData)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.True(t, tl.Parallel, tl.Name)
		assert.True(t, tl.Price.Equal(tool.DefaultPrice), tl.Name)
	}
	assert.Equal(t, []string{"dexscreener_search_token", "dexscreener_get_pair_info",
		"dexscreener_get_token_pairs", "dexscreener_get_tokens_info"}, names)
	info := searchToken.Info()
	assert.Contains(t, info.Required, "query")
	assert.NotContains(t, info.Required, "sort_by")
	assert.Contains(t, info.Description, "Returns top 25 results")
}

func TestSearchToken(t *testing.T) {
	f, ctx := setup(t, map[string]string{
		"/latest/dex/search": `{"schemaVersion":"1.0.0","pairs":[` + p1 + `,` + p2 + `,null,` + p3 + `,` + p4 + `]}`,
	})

	out := call(t, ctx, searchToken, map[string]any{"query": "WIF"})
	assert.Contains(t, out["disclaimer"], "unofficial or malicious")
	assert.Equal(t, []string{"0xp2", "0xp3", "0xp1", "0xp4"}, addresses(out, "pairs"), "by liquidity")
	assert.Equal(t, "/latest/dex/search?q=WIF", f.last())
	first := out["pairs"].([]any)[0].(map[string]any)
	assert.NotContains(t, first, "boosts")
	assert.NotContains(t, first["info"], "header")

	// $TICKER searches without the "$" and keeps exact symbol matches.
	out = call(t, ctx, searchToken, map[string]any{"query": "$wif", "sort_by": "volume", "volume_timeframe": "1_hour"})
	assert.Equal(t, "/latest/dex/search?q=wif", f.last())
	assert.Equal(t, []string{"0xp1", "0xp3", "0xp4"}, addresses(out, "pairs"))

	// Addresses match the pair, base or quote token, case-insensitively.
	out = call(t, ctx, searchToken, map[string]any{"query": "0xAAA"})
	assert.Equal(t, []string{"0xp1"}, addresses(out, "pairs"))

	out = call(t, ctx, searchToken, map[string]any{"query": "$BONK"})
	assert.Contains(t, out["message"], "no match for ticker '$BONK'")
	assert.Empty(t, out["pairs"])

	text, isErr, err := tooltest.Call(ctx, searchToken, map[string]any{"query": "WIF", "sort_by": "price"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "invalid sort_by")

	n := len(f.urls)
	for tl, in := range map[*tool.Tool]map[string]any{
		searchToken:   {"query": "$"},
		getPairInfo:   {"chain_id": "solana", "pair_address": " "},
		getTokenPairs: {"chain_id": "", "token_address": "0xaaa"},
		getTokensInfo: {"chain_id": "", "token_addresses": []string{"0xaaa"}},
	} {
		text, isErr, err := tooltest.Call(ctx, tl, in)
		require.NoError(t, err)
		assert.True(t, isErr, tl.Name)
		assert.Contains(t, text, "is required", tl.Name)
	}
	assert.Len(t, f.urls, n, "blank arguments never reach the API")
}

func TestSearchTokenCapsResults(t *testing.T) {
	pairs := make([]string, 30)
	for i := range pairs {
		pairs[i] = pairJSON(fmt.Sprintf("0x%d", i), "T", "0xt", "0xq", float64(i), 0, 0)
	}
	_, ctx := setup(t, map[string]string{"/latest/dex/search": `{"pairs":[` + strings.Join(pairs, ",") + `]}`})
	out := call(t, ctx, searchToken, map[string]any{"query": "T"})
	got := addresses(out, "pairs")
	require.Len(t, got, maxSearchResults)
	assert.Equal(t, "0x29", got[0])
}

func TestGetPairInfo(t *testing.T) {
	f, ctx := setup(t, map[string]string{
		"/latest/dex/pairs/solana/0xp1":   `{"schemaVersion":"1.0.0","pairs":[` + p1 + `],"pair":` + p1 + `}`,
		"/latest/dex/pairs/solana/0xp2":   `{"schemaVersion":"1.0.0","pairs":[null,` + p2 + `]}`,
		"/latest/dex/pairs/solana/0xnone": `{"schemaVersion":"1.0.0","pairs":null,"pair":null}`,
	})
	out := call(t, ctx, getPairInfo, map[string]any{"chain_id": "solana", "pair_address": "0xp1"})
	assert.Equal(t, "0xp1", out["pair"].(map[string]any)["pairAddress"])
	assert.Equal(t, "solana", out["chain_id"])

	out = call(t, ctx, getPairInfo, map[string]any{"chain_id": "solana", "pair_address": "0xp2"})
	assert.Equal(t, "0xp2", out["pair"].(map[string]any)["pairAddress"])

	out = call(t, ctx, getPairInfo, map[string]any{"chain_id": "solana", "pair_address": "0xnone"})
	assert.Contains(t, out["message"], "pair not found")
	assert.Equal(t, "solana/0xnone", out["query_info"])

	// Upstream failures are tool errors.
	text, isErr, err := tooltest.Call(ctx, getPairInfo, map[string]any{"chain_id": "solana", "pair_address": "0xboom"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "DexScreener API request failed with status 500")
	assert.Equal(t, "/latest/dex/pairs/solana/0xboom", f.last())
}

func TestGetTokenPairs(t *testing.T) {
	_, ctx := setup(t, map[string]string{
		"/token-pairs/v1/solana/0xaaa":   `[` + p1 + `,` + p2 + `]`,
		"/token-pairs/v1/solana/0xempty": `[]`,
		"/token-pairs/v1/solana/0xobj":   `{"pairs":[]}`,
	})
	out := call(t, ctx, getTokenPairs, map[string]any{"chain_id": "solana", "token_address": "0xaaa"})
	assert.Equal(t, []string{"0xp2", "0xp1"}, addresses(out, "pairs"))
	assert.EqualValues(t, 2, out["total_pairs"])
	assert.Equal(t, "0xaaa", out["token_address"])

	out = call(t, ctx, getTokenPairs, map[string]any{"chain_id": "solana", "token_address": "0xempty"})
	assert.Contains(t, out["message"], "no trading pairs found for this token")

	// A changed response shape fails instead of reading as "no pairs".
	text, isErr, err := tooltest.Call(ctx, getTokenPairs, map[string]any{"chain_id": "solana", "token_address": "0xobj"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to parse DexScreener API response")
}

func TestGetTokensInfo(t *testing.T) {
	f, ctx := setup(t, map[string]string{
		"/tokens/v1/solana/0xAAA,0xBBB": `[` + pairJSON("0xp1", "A", "0xaaa", "0xweth", 10, 0, 0) + `,` +
			pairJSON("0xp2", "B", "0xbbb", "0xAAA", 50, 0, 0) + `]`,
		"/tokens/v1/solana/0xCCC": `[]`,
	})
	out := call(t, ctx, getTokensInfo, map[string]any{
		"chain_id": "solana", "token_addresses": []string{"0xAAA", "0xBBB", "0xAAA"}})
	assert.Equal(t, "/tokens/v1/solana/0xAAA,0xBBB", f.last())
	assert.Equal(t, []any{"0xAAA", "0xBBB"}, out["requested_addresses"])
	assert.EqualValues(t, 2, out["found_tokens"])
	assert.EqualValues(t, 2, out["total_pairs"])
	tokens := out["tokens_data"].(map[string]any)
	assert.Equal(t, []string{"0xp2", "0xp1"}, addresses(tokens, "0xaaa"), "base and quote, by liquidity")
	assert.Equal(t, []string{"0xp2"}, addresses(tokens, "0xbbb"))
	assert.NotContains(t, tokens, "0xweth", "only requested tokens are grouped")

	out = call(t, ctx, getTokensInfo, map[string]any{"chain_id": "solana", "token_addresses": []string{"0xCCC"}})
	assert.Contains(t, out["message"], "no trading pairs found for any of the specified tokens")
	assert.EqualValues(t, 0, out["found_tokens"])

	tooMany := make([]string, maxTokensBatch+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("0x%d", i)
	}
	for want, addrs := range map[string][]string{
		"at least one token address": {},
		"maximum 30 token addresses": tooMany,
	} {
		text, isErr, err := tooltest.Call(ctx, getTokensInfo, map[string]any{"chain_id": "solana", "token_addresses": addrs})
		require.NoError(t, err)
		assert.True(t, isErr)
		assert.Contains(t, text, want)
	}
}
