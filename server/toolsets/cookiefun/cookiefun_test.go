package cookiefun

import (
	"context"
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

// request is what the fake server saw last.
type request struct {
	Method string
	Path   string
	Key    string
	Body   map[string]any
}

// setup serves responses by path and records the last request.
func setup(t *testing.T, responses map[string]string) (context.Context, *request) {
	seen := &request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Method, seen.Path, seen.Key = r.Method, r.URL.Path, r.Header.Get("x-api-key")
		seen.Body = nil
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &seen.Body)
		}
		resp, ok := responses[r.URL.Path]
		if !ok {
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(srv.Close)
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.CookieFun = "key1"
	return tooltest.Context(env), seen
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("cookiefun")
	require.True(t, ok)
	var names []string
	for _, tl := range ts.Tools {
		names = append(names, tl.Name)
		assert.Equal(t, "70", tl.Price.String())
	}
	assert.ElementsMatch(t, []string{
		"cookiefun_get_sectors", "cookiefun_get_account_details", "cookiefun_get_account_smart_followers",
		"cookiefun_search_accounts", "cookiefun_get_account_feed",
	}, names)
	assert.NotEmpty(t, ts.IconData)
	assert.True(t, ts.Web3)
	assert.False(t, ts.IsAvailable(tooltest.Env(t)))
	info := getAccountFeed.Info()
	assert.Contains(t, info.Parameters, "userId")
	assert.Contains(t, info.Parameters, "sortOrder")
	assert.NotContains(t, info.Required, "username")
	assert.Contains(t, searchAccounts.Info().Required, "searchQuery")
}

func TestGetSectors(t *testing.T) {
	ctx, seen := setup(t, map[string]string{
		"/sectors": `{"success":true,"ok":{"entries":[{"id":"s1","name":"DeFi"}]}}`,
	})
	text, isErr, err := tooltest.Call(ctx, getSectors, map[string]any{})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `[{"id":"s1","name":"DeFi"}]`, text)
	assert.Equal(t, http.MethodGet, seen.Method)
	assert.Equal(t, "key1", seen.Key)
}

func TestGetAccountDetails(t *testing.T) {
	ctx, seen := setup(t, map[string]string{
		"/account/": `{"success":true,"ok":{"username":"alice","followersCount":10}}`,
	})
	text, isErr, err := tooltest.Call(ctx, getAccountDetails, map[string]any{"username": "alice"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"username":"alice","followersCount":10}`, text)
	assert.Equal(t, http.MethodPost, seen.Method)
	assert.Equal(t, map[string]any{"username": "alice"}, seen.Body)
}

func TestGetAccountDetailsTopLevelEntries(t *testing.T) {
	ctx, _ := setup(t, map[string]string{"/account/": `{"entries":[{"username":"bob"}]}`})
	text, isErr, err := tooltest.Call(ctx, getAccountDetails, map[string]any{"userId": "42"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"username":"bob"}`, text)
}

func TestGetAccountSmartFollowers(t *testing.T) {
	ctx, seen := setup(t, map[string]string{
		"/account/smart-followers": `{"success":true,"ok":[{"username":"whale"}]}`,
	})
	text, isErr, err := tooltest.Call(ctx, getAccountSmartFollowers, map[string]any{"userId": "42"})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `[{"username":"whale"}]`, text)
	assert.Equal(t, map[string]any{"userId": "42"}, seen.Body)
}

func TestSearchAccounts(t *testing.T) {
	ctx, seen := setup(t, map[string]string{
		"/account/query": `{"results":[{"username":"carol"}]}`,
	})
	text, isErr, err := tooltest.Call(ctx, searchAccounts, map[string]any{"searchQuery": "base", "sortBy": 0})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `[{"username":"carol"}]`, text)
	// An explicit zero enum value is sent; omitted ones are not.
	assert.Equal(t, map[string]any{"searchQuery": "base", "sortBy": float64(0)}, seen.Body)
}

func TestGetAccountFeed(t *testing.T) {
	ctx, seen := setup(t, map[string]string{
		"/account/feed": `{"success":true,"ok":{"entries":[{"text":"gm"}]}}`,
	})
	text, isErr, err := tooltest.Call(ctx, getAccountFeed, map[string]any{
		"username": "alice", "type": 0, "hasMedia": false, "startDate": "01/01/2026",
	})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `[{"text":"gm"}]`, text)
	assert.Equal(t, map[string]any{
		"username": "alice", "type": float64(0), "hasMedia": false, "startDate": "01/01/2026",
	}, seen.Body)
}

func TestErrors(t *testing.T) {
	ctx, _ := setup(t, map[string]string{"/sectors": `{"success":false,"error":"quota exceeded"}`})

	text, isErr, err := tooltest.Call(ctx, getSectors, map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "error fetching sectors: quota exceeded")

	text, isErr, err = tooltest.Call(ctx, getAccountFeed, map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "either username or userId must be provided")

	text, isErr, err = tooltest.Call(ctx, searchAccounts, map[string]any{"searchQuery": ""})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "searchQuery is required")

	// The fake has no smart-followers route: HTTP errors surface.
	text, isErr, err = tooltest.Call(ctx, getAccountSmartFollowers, map[string]any{"username": "x"})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "404")
}
