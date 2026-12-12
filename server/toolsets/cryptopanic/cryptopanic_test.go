package cryptopanic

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

const fixture = `{"count":3,"results":[
 {"title":"ETH breaks out","published_at":"2026-10-10T10:00:00Z","source":{"domain":"coindesk.com"}},
 {"title":"ETH breaks out","published_at":"2026-10-10T09:00:00Z","source":{"domain":"other.com"}},
 {"title":"Gas fees drop"}]}`

func setup(t *testing.T, h http.HandlerFunc) *tool.Env {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	old := postsURL
	postsURL = srv.URL + "/api/v1/posts/"
	t.Cleanup(func() { postsURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.CryptoPanic = "secret-key"
	return env
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("cryptopanic")
	require.True(t, ok)
	require.Len(t, ts.Tools, 2)
	assert.Equal(t, "fetch_crypto_news", ts.Tools[0].Name)
	assert.Equal(t, "fetch_crypto_sentiment", ts.Tools[1].Name)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestFetchNews(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "secret-key", q.Get("auth_token"))
		assert.Equal(t, "ETH", q.Get("currencies"))
		assert.Equal(t, "-published_at", q.Get("sort"))
		_, _ = w.Write([]byte(fixture))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), fetchCryptoNews, map[string]any{"query": "eth news", "currency": "eth"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	var out struct {
		Currency  string     `json:"currency"`
		NewsItems []newsItem `json:"news_items"`
		Summary   string     `json:"summary"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Equal(t, "ETH", out.Currency)
	assert.Equal(t, []newsItem{
		{Title: "ETH breaks out", PublishedAt: "2026-10-10T10:00:00Z", Source: "coindesk.com"},
		{Title: "Gas fees drop", PublishedAt: "Unknown", Source: "CryptoPanic"},
	}, out.NewsItems)
	assert.Equal(t, "Fetched 2 unique news posts for ETH, sorted by recency.", out.Summary)
}

func TestFetchSentiment(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "BTC", r.URL.Query().Get("currencies"), "unsupported currencies fall back to BTC")
		_, _ = w.Write([]byte(fixture))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), fetchCryptoSentiment, map[string]any{"currency": "doge"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.EqualValues(t, 2, out["total_posts"])
	assert.Equal(t, []any{"ETH breaks out", "Gas fees drop"}, out["headlines"])
	assert.Contains(t, out["prompt"], "BTC Headlines (2 posts):\n1. ETH breaks out\n2. Gas fees drop\n\nAnalyze these headlines for BTC.")
}

func TestErrorsHideKey(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	})
	ctx := tooltest.Context(env)
	text, isErr, err := tooltest.Call(ctx, fetchCryptoSentiment, map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "failed to fetch news for analysis")
	assert.Contains(t, text, "403")

	// A transport error must not echo the request URL, which holds the key.
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	postsURL = srv.URL
	text, isErr, err = tooltest.Call(ctx, fetchCryptoNews, map[string]any{"query": "q"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "error fetching news from CryptoPanic")
	assert.NotContains(t, text, "secret-key")
}
