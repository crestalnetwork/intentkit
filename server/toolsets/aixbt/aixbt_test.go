package aixbt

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
	old := baseURL
	baseURL = srv.URL
	t.Cleanup(func() { baseURL = old })
	env := tooltest.Env(t)
	env.Config.Tools.Aixbt = "k"
	return env
}

func TestRegistered(t *testing.T) {
	ts, ok := tool.Get("aixbt")
	require.True(t, ok)
	require.Len(t, ts.Tools, 1)
	assert.Equal(t, "aixbt_projects", ts.Tools[0].Name)
	assert.Equal(t, "100", ts.Tools[0].Price.String())
	assert.NotEmpty(t, ts.IconData)
	env := tooltest.Env(t)
	assert.False(t, ts.IsAvailable(env))
	env.Config.Tools.Aixbt = "k"
	assert.True(t, ts.IsAvailable(env))
}

func TestProjects(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/projects", r.URL.Path)
		assert.Equal(t, "k", r.Header.Get("x-api-key"))
		q := r.URL.Query()
		assert.Equal(t, "50", q.Get("limit"), "limit is capped at 50")
		assert.Equal(t, "VIRTUAL", q.Get("ticker"))
		assert.Equal(t, "0.5", q.Get("minScore"))
		assert.False(t, q.Has("name"))
		_, _ = w.Write([]byte(`{ "status": 200, "data": [ {"name": "Virtuals"} ] }`))
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), projects,
		map[string]any{"limit": 80, "ticker": "VIRTUAL", "minScore": 0.5})
	require.NoError(t, err)
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"status":200,"data":[{"name":"Virtuals"}]}`, text)
	assert.NotContains(t, text, " ")
}

func TestProjectsUpstreamError(t *testing.T) {
	env := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	text, isErr, err := tooltest.Call(tooltest.Context(env), projects, map[string]any{})
	require.NoError(t, err)
	assert.True(t, isErr)
	assert.Contains(t, text, "401")
}
