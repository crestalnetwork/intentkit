package elfa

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

const mentionsFixture = `{"success":true,"data":[{"tweetId":"1840000000000000001","link":"https://x.com/a/1",
 "likeCount":10,"viewCount":12345678901,"mentionedAt":"2026-10-10T00:00:00Z","content":"dropped",
 "account":{"username":"alice","isVerified":true,"id":9},"repostBreakdown":{"smart":1,"ct":2}}],
 "metadata":{"total":1,"page":1}}`

// setup serves body for every request after checking it with check.
func setup(t *testing.T, body string, check func(r *http.Request)) *tool.Env {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "k", r.Header.Get("x-elfa-api-key"))
		if check != nil {
			check(r)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.Elfa = "k"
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
	ts, ok := tool.Get("elfa")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.Equal(t, "15", tl.Price.String(), tl.Name)
	}
	assert.Equal(t, []string{"elfa_get_top_mentions", "elfa_search_mentions", "elfa_get_trending_tokens", "elfa_get_smart_stats"}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
}

func TestGetTopMentions(t *testing.T) {
	env := setup(t, mentionsFixture, func(r *http.Request) {
		assert.Equal(t, "/data/top-mentions", r.URL.Path)
		q := r.URL.Query()
		assert.Equal(t, "ETH", q.Get("ticker"))
		assert.Equal(t, "1h", q.Get("timeWindow"))
		assert.Equal(t, "1", q.Get("page"))
		assert.Equal(t, "10", q.Get("pageSize"))
	})
	out := run(t, env, getTopMentions, map[string]any{"ticker": "ETH"})
	assert.Equal(t, true, out["success"])
	m := out["data"].([]any)[0].(map[string]any)
	assert.Equal(t, "1840000000000000001", m["tweetId"])
	assert.InDelta(t, 12345678901, m["viewCount"], 0)
	assert.NotContains(t, m, "content")
	assert.Equal(t, map[string]any{"username": "alice", "isVerified": true}, m["account"])
	assert.Equal(t, map[string]any{"total": 1.0, "page": 1.0}, out["metadata"])
}

func TestSearchMentions(t *testing.T) {
	env := setup(t, mentionsFixture, func(r *http.Request) {
		assert.Equal(t, "/data/keyword-mentions", r.URL.Path)
		q := r.URL.Query()
		assert.Equal(t, "30", q.Get("limit"), "limit is capped at 30")
		assert.Equal(t, "or", q.Get("searchType"))
		assert.Equal(t, "7d", q.Get("timeWindow"))
		assert.Equal(t, "bitcoin,etf", q.Get("keywords"))
		assert.False(t, q.Has("cursor"))
	})
	out := run(t, env, searchMentions, map[string]any{"keywords": "bitcoin,etf", "limit": 100})
	assert.Len(t, out["data"], 1)
}

func TestSearchMentionsNeedsCriteria(t *testing.T) {
	ctx := tooltest.Context(tooltest.Env(t))
	text, isErr, err := tooltest.Call(ctx, searchMentions, map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "either keywords or accountName")
}

func TestGetTrendingTokens(t *testing.T) {
	env := setup(t, `{"success":true,"data":{"total":2,"data":[
		{"token":"btc","current_count":10,"previous_count":5,"change_percent":100,"extra":1}]},"metadata":{}}`,
		func(r *http.Request) {
			assert.Equal(t, "/aggregations/trending-tokens", r.URL.Path)
			assert.Equal(t, "50", r.URL.Query().Get("pageSize"))
			assert.Equal(t, "5", r.URL.Query().Get("minMentions"))
		})
	out := run(t, env, getTrendingTokens, map[string]any{})
	assert.Equal(t, []any{map[string]any{"token": "btc", "current_count": 10.0, "previous_count": 5.0, "change_percent": 100.0}}, out["data"])
}

func TestGetSmartStats(t *testing.T) {
	env := setup(t, `{"smartFollowingCount":3,"followerCount":1000}`, func(r *http.Request) {
		assert.Equal(t, "/account/smart-stats", r.URL.Path)
		assert.Equal(t, "alice", r.URL.Query().Get("username"))
	})
	out := run(t, env, getSmartStats, map[string]any{"username": "alice"})
	assert.Equal(t, true, out["success"], "non-envelope responses count as success")
	assert.Equal(t, map[string]any{"smartFollowingCount": 3.0, "followerCount": 1000.0}, out["data"])
}

func TestUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	text, isErr, err := tooltest.Call(tooltest.Context(tooltest.Env(t)), getSmartStats, map[string]any{"username": "a"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "error from Elfa API")
	assert.Contains(t, text, "429")
}

func TestMissingMetadataIsEmptyObject(t *testing.T) {
	env := setup(t, `{"success":true,"data":{"followerCount":1}}`, nil)
	out := run(t, env, getSmartStats, map[string]any{"username": "a"})
	assert.Equal(t, map[string]any{}, out["metadata"])
}
