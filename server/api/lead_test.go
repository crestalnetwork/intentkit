package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/lead"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/teams"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// newLocalWithLead serves the local API with the team lead wired in.
func newLocalWithLead(t *testing.T, fm *fakellm.Model) *client {
	t.Helper()
	db := testdb.New(t)
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 100_000, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, fm)
	env := &tool.Env{
		Config:   &config.Config{MaxConcurrentRuns: 4, MaxSteps: 5},
		DB:       db,
		HTTP:     http.DefaultClient,
		Guarded:  http.DefaultClient,
		LLM:      reg,
		Settings: models.NewSettings(db),
		Log:      zap.NewNop(),
	}
	require.NoError(t, models.EnsureBuiltinTeam(context.Background(), db, models.SystemID))
	eng := engine.New(engine.Options{Env: env})
	h, err := New(Options{Env: env, Engine: eng, Mode: ModeLocal, Lead: lead.New(env)})
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); eng.Wait() })
	return &client{t: t, base: srv.URL}
}

func TestLeadChannelRoutes(t *testing.T) {
	fm := &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart { return fakellm.TextParts("hello from lead") }}
	c := newLocalWithLead(t, fm)
	var e apiError

	assert.Equal(t, http.StatusBadRequest, c.do("POST", "/lead/channels/slack", map[string]any{"workspace_id": "W", "bot_token": "x"}, &e))
	assert.Equal(t, "UnsupportedChannel", e.Error, "Slack installs only through OAuth")
	assert.Equal(t, http.StatusBadRequest, c.do("POST", "/lead/channels/telegram", map[string]any{}, &e))
	assert.Equal(t, "InvalidChannelConfig", e.Error)

	var ch models.TeamChannel
	require.Equal(t, http.StatusOK, c.do("POST", "/lead/channels/telegram", map[string]any{"token": "1:x"}, &ch))
	assert.NotContains(t, ch.Config.Data, "token", "responses leave bot tokens out")
	assert.NotContains(t, ch.Config.Data, "channel_type", "path parameters stay out of the config")

	var list []models.TeamChannel
	require.Equal(t, http.StatusOK, c.do("GET", "/lead/channels", nil, &list))
	require.Len(t, list, 1)
	assert.NotContains(t, list[0].Config.Data, "token")
	var def teams.DefaultChannel
	require.Equal(t, http.StatusOK, c.do("GET", "/lead/channel/default", nil, &def))
	assert.Equal(t, "telegram", *def.DefaultChannel)
	var st lead.TelegramStatus
	require.Equal(t, http.StatusOK, c.do("GET", "/lead/channels/telegram/status", nil, &st))
	assert.Equal(t, "pending", *st.Status)

	var page models.ChatMessagePage
	require.Equal(t, http.StatusOK, c.do("GET", "/lead/channel/default/messages", nil, &page))
	assert.Empty(t, page.Data)

	for _, path := range []string{"/core/execute", "/core/stream", "/core/lead/execute", "/core/lead/set-push-channel", "/core/lead/channel-bind"} {
		assert.Equal(t, http.StatusNotFound, c.do("POST", path, nil, nil))
	}

	assert.Equal(t, http.StatusNoContent, c.do("DELETE", "/lead/channels/telegram", nil, nil))
	require.Equal(t, http.StatusOK, c.do("GET", "/lead/channels", nil, &list))
	assert.Empty(t, list)
}
