package carv

import (
	"encoding/json"
	"io"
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
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.Carv = "k"
	return env
}

func run(t *testing.T, env *tool.Env, tl *tool.Tool, in any) map[string]any {
	t.Helper()
	text, isErr, err := tooltest.Call(tooltest.Context(env), tl, in)
	require.NoError(t, err)
	require.False(t, isErr, text)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	return out
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("carv")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
	}
	assert.Equal(t, []string{"carv_onchain_query", "carv_token_info_and_price", "carv_fetch_news"}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestOnchainQuery(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/ai-agent-backend/sql_query_by_llm", r.URL.Path)
		assert.Equal(t, "k", r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		assert.JSONEq(t, `{"question":"biggest tx today"}`, string(body))
		_, _ = w.Write([]byte(`{"code":0,"data":{"column_infos":["hash","value"],"rows":[
			{"items":["0xa",1500000000000000000]},{"items":["0xb","123456789012345678901234"]},{"items":["0xc","n/a"]}]}}`))
	})
	out := run(t, env, onchainQuery, map[string]any{"question": "biggest tx today", "chain": "Ethereum"})
	assert.Equal(t, true, out["success"])
	rows := out["rows"].([]any)
	assert.Equal(t, "1.5 ETH", rows[0].(map[string]any)["items"].([]any)[1])
	assert.Equal(t, "123456.789012345678901234 ETH", rows[1].(map[string]any)["items"].([]any)[1])
	assert.Equal(t, "n/a", rows[2].(map[string]any)["items"].([]any)[1])
}

func TestOnchainQueryUnsupportedChain(t *testing.T) {
	ctx := tooltest.Context(tooltest.Env(t))
	text, isErr, err := tooltest.Call(ctx, onchainQuery, map[string]any{"question": "q", "chain": "tron"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "unsupported chain")
}

func TestTokenInfoFallback(t *testing.T) {
	var tickers []string
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		ticker := r.URL.Query().Get("ticker")
		tickers = append(tickers, ticker)
		if ticker == "virtual-protocol" {
			_, _ = w.Write([]byte(`{"data":{"ticker":"virtual","price":2.5,"platform":{"id":"base"}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"ticker":"virtual","price":0}}`))
	})
	out := run(t, env, tokenInfoAndPrice, map[string]any{"ticker": "virtual", "token_name": " Virtual  Protocol", "amount": 3})
	assert.Equal(t, []string{"virtual", "virtual-protocol"}, tickers)
	assert.Equal(t, 2.5, out["price"])
	assert.Equal(t, "3 VIRTUAL is worth $7.5", out["additional_info"])
}

func TestTokenInfoDefaultAmount(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"price":3000.123}}`))
	})
	out := run(t, env, tokenInfoAndPrice, map[string]any{"ticker": "eth", "token_name": "ethereum"})
	assert.Equal(t, "1 ETH is worth $3000.12", out["additional_info"])
}

func TestTokenInfoNoPriceAfterFallback(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"price":0}}`))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), tokenInfoAndPrice, map[string]any{"ticker": "x", "token_name": "y"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "with fallback")
}

func TestFetchNews(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/ai-agent-backend/news", r.URL.Path)
		_, _ = w.Write([]byte(`{"data":{"infos":[{"title":"t","url":"u","card_text":"c"}]}}`))
	})
	out := run(t, env, fetchNews, map[string]any{})
	assert.Len(t, out["infos"], 1)
}

func TestAPIErrors(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ai-agent-backend/news" {
			_, _ = w.Write([]byte(`{"data":{"items":[]}}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad question"}`))
	})
	ctx := tooltest.Context(env)
	text, isErr, err := tooltest.Call(ctx, onchainQuery, map[string]any{"question": "?", "chain": "base"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "CARV API error (400): bad question")

	text, isErr, err = tooltest.Call(ctx, fetchNews, map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "'infos' list")
}

func TestOnchainQueryKeepsUpstreamSuccess(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"success":false,"column_infos":[],"rows":[]}}`))
	})
	out := run(t, env, onchainQuery, map[string]any{"question": "q", "chain": "solana"})
	assert.Equal(t, false, out["success"], "an explicit false status takes precedence over the default")
}
