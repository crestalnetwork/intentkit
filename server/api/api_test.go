package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/engine"
	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/llm"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/tool"
)

type client struct {
	t    *testing.T
	base string
}

func newLocal(t *testing.T, fm *fakellm.Model) *client {
	t.Helper()
	info := &llm.ModelInfo{ID: "fake", Name: "Fake", Provider: llm.ProviderOpenRouter,
		ContextLength: 100_000, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60}
	reg, err := llm.NewRegistry(&config.LLM{}, llm.NewCatalog([]*llm.ModelInfo{info}), http.DefaultClient)
	require.NoError(t, err)
	reg.Override(info, fm)
	return newLocalWithRegistry(t, reg)
}

func newLocalWithRegistry(t *testing.T, reg *llm.Registry) *client {
	t.Helper()
	db := testdb.New(t)
	env := &tool.Env{
		Config:   &config.Config{MaxConcurrentRuns: 4, MaxSteps: 5},
		DB:       db,
		HTTP:     http.DefaultClient,
		Guarded:  http.DefaultClient,
		LLM:      reg,
		Settings: models.NewSettings(db),
		Log:      zap.NewNop(),
	}
	eng := engine.New(engine.Options{Env: env})
	h, err := New(Options{Env: env, Engine: eng, Mode: ModeLocal})
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(func() { srv.Close(); eng.Wait() })
	return &client{t: t, base: srv.URL}
}

// do sends a JSON request and decodes a JSON response into out.
func (c *client) do(method, path string, body any, out any) int {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(c.t, err)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, r)
	require.NoError(c.t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(c.t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(c.t, err)
	if out != nil && len(data) > 0 {
		require.NoError(c.t, json.Unmarshal(data, out), string(data))
	}
	return resp.StatusCode
}

func TestEmptyModelCatalogReturnsList(t *testing.T) {
	cfg := &config.Config{}
	catalog, err := llm.LoadCatalog(&cfg.LLM)
	require.NoError(t, err)
	reg, err := llm.NewRegistry(&cfg.LLM, catalog, http.DefaultClient)
	require.NoError(t, err)
	h, err := New(Options{Env: &tool.Env{Config: cfg, LLM: reg, Log: zap.NewNop()}, Mode: ModeLocal})
	require.NoError(t, err)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/metadata/llms", nil))
	require.Equal(t, http.StatusOK, res.Code)
	assert.JSONEq(t, "[]", res.Body.String())
}

func TestModelSelectionPreservesProvider(t *testing.T) {
	var infos []*llm.ModelInfo
	for _, provider := range []llm.Provider{llm.ProviderOpenAICompatible, llm.ProviderAnthropicCompatible} {
		infos = append(infos, &llm.ModelInfo{ID: "shared", Name: "Shared", Provider: provider,
			ContextLength: 100_000, OutputLength: 1000, Enabled: true, TimeoutSeconds: 60})
	}
	cat := llm.NewCatalog(infos)
	reg, err := llm.NewRegistry(&config.LLM{}, cat, http.DefaultClient)
	require.NoError(t, err)
	for _, info := range infos {
		reg.Override(info, &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart {
			return fakellm.TextParts(string(info.Provider))
		}})
	}
	c := newLocalWithRegistry(t, reg)
	var rows []llm.ModelInfo
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/metadata/llms", nil, &rows))
	require.Len(t, rows, 2)
	assert.NotEqual(t, rows[0].ID, rows[1].ID)
	assert.ElementsMatch(t, []string{rows[0].ID, rows[1].ID}, cat.ModelIDs())
	for _, row := range rows {
		selected, err := cat.Get(row.ID)
		require.NoError(t, err)
		assert.Equal(t, row.Provider, selected.Provider)
	}

	// A bare ID still uses the old default. An explicit choice of the
	// other provider must survive saving, editing and running the agent.
	preferred, err := cat.Get("shared")
	require.NoError(t, err)
	require.Equal(t, llm.ProviderAnthropicCompatible, preferred.Provider)
	choice := infos[0].Key()
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/agents", map[string]any{"id": "choice", "model": choice}, nil))
	require.Equal(t, http.StatusOK, c.do(http.MethodPatch, "/agents/choice", map[string]any{"name": "Choice"}, nil))
	var edited models.Agent
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents/choice/editable", nil, &edited))
	assert.Equal(t, choice, edited.Model)
	var chat models.Chat
	require.Equal(t, http.StatusOK, c.do(http.MethodPost, "/agents/choice/chats", nil, &chat))
	var replies []models.ChatMessage
	require.Equal(t, http.StatusOK, c.do(http.MethodPost, "/agents/choice/chats/"+chat.ID+"/messages", map[string]any{"message": "hi"}, &replies))
	require.Len(t, replies, 1)
	assert.Equal(t, string(llm.ProviderOpenAICompatible), replies[0].Message)
}

func TestInvalidAgentReplacementPreservesSettings(t *testing.T) {
	c := newLocal(t, &fakellm.Model{})
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/agents", map[string]any{"id": "keep", "name": "Original"}, nil))
	// A truncated read of the oversized request leaves a valid JSON object.
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"missing", "", http.StatusUnprocessableEntity},
		{"null", "null", http.StatusUnprocessableEntity},
		{"oversized", "{}" + strings.Repeat(" ", 1<<20), http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPut, c.base+"/agents/keep", strings.NewReader(tc.body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			assert.Equal(t, tc.status, res.StatusCode)
			var current map[string]any
			require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents/keep", nil, &current))
			assert.Equal(t, "Original", current["name"])
		})
	}
}

func TestErrorShape(t *testing.T) {
	c := newLocal(t, &fakellm.Model{})
	var e apiError
	assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/agents/ghost", nil, &e))
	assert.Equal(t, apiError{Error: "AgentNotFound", Msg: "Agent 'ghost' not found"}, e)

	assert.Equal(t, http.StatusBadRequest, c.do(http.MethodPost, "/agents", map[string]any{"model": "nope"}, &e))
	assert.Equal(t, "ModelNotFound", e.Error)

	assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/no/such/route", nil, &e))
	assert.Equal(t, "BadRequest", e.Error)
}

func TestAgentCRUD(t *testing.T) {
	c := newLocal(t, &fakellm.Model{})
	var a map[string]any
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/agents",
		map[string]any{"id": "crud", "name": "Crud", "system_prompt": "secret prompt"}, &a))
	assert.Equal(t, "crud", a["id"])
	assert.NotContains(t, a, "system_prompt", "private fields are hidden")

	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents/crud/editable", nil, &a))
	assert.Equal(t, "secret prompt", a["system_prompt"])

	require.Equal(t, http.StatusOK, c.do(http.MethodPatch, "/agents/crud", map[string]any{"name": "Renamed"}, &a))
	assert.Equal(t, "Renamed", a["name"])
	assert.Equal(t, "secret prompt", a["system_prompt"].(string), "patch keeps other fields")

	// The bot token is write-only: never rendered, kept when a config is
	// written back without it, cleared with "".
	tg := func(cfg map[string]any) map[string]any {
		t.Helper()
		require.Equal(t, http.StatusOK, c.do(http.MethodPatch, "/agents/crud", map[string]any{"telegram_config": cfg}, nil))
		var out map[string]any
		require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents/crud/editable", nil, &out))
		return out
	}
	a = tg(map[string]any{"token": "123:secret", "group_mode": "mention"})
	assert.Equal(t, map[string]any{"group_mode": "mention"}, a["telegram_config"])
	assert.Equal(t, true, a["has_telegram_self_key"])
	a = tg(map[string]any{"group_mode": "all"})
	assert.Equal(t, map[string]any{"group_mode": "all"}, a["telegram_config"])
	assert.Equal(t, true, a["has_telegram_self_key"], "kept")
	a = tg(map[string]any{"token": ""})
	assert.Equal(t, false, a["has_telegram_self_key"], "cleared")

	var list []map[string]any
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents", nil, &list))
	require.Len(t, list, 1)

	require.Equal(t, http.StatusNoContent, c.do(http.MethodPut, "/agents/crud/archive", nil, nil))
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents", nil, &list))
	assert.Empty(t, list)
}

func TestChatNonStreamingAndStreaming(t *testing.T) {
	fm := &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart { return fakellm.TextParts("hello there") }}
	c := newLocal(t, fm)
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/agents", map[string]any{"id": "talk"}, nil))
	var chat models.Chat
	require.Equal(t, http.StatusOK, c.do(http.MethodPost, "/agents/talk/chats", nil, &chat))
	require.NotEmpty(t, chat.ID)

	var msgs []models.ChatMessage
	require.Equal(t, http.StatusOK, c.do(http.MethodPost, "/agents/talk/chats/"+chat.ID+"/messages",
		map[string]any{"message": "hi"}, &msgs))
	require.Len(t, msgs, 1)
	assert.Equal(t, models.AuthorAgent, msgs[0].AuthorType)
	assert.Equal(t, "hello there", msgs[0].Message)

	var recovered []models.ChatMessage
	require.Equal(t, http.StatusOK, c.do(http.MethodPost, "/agents/talk/chats/"+chat.ID+"/messages/retry", nil, &recovered))
	require.Len(t, recovered, 1)
	assert.Equal(t, msgs[0].ID, recovered[0].ID)

	// Streaming: SSE events with full chat messages, then [DONE].
	body, _ := json.Marshal(map[string]any{"message": "again", "stream": true})
	resp, err := http.Post(c.base+"/agents/talk/chats/"+chat.ID+"/messages", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, "text/event-stream; charset=utf-8", resp.Header.Get("Content-Type"))
	var datas []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			assert.Equal(t, "event: message", line)
		}
		if d, ok := strings.CutPrefix(line, "data: "); ok {
			datas = append(datas, d)
		}
	}
	require.NotEmpty(t, datas)
	assert.Equal(t, "[DONE]", datas[len(datas)-1])
	var last models.ChatMessage
	require.NoError(t, json.Unmarshal([]byte(datas[len(datas)-2]), &last))
	assert.Equal(t, "hello there", last.Message)

	var page models.ChatMessagePage
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents/talk/chats/"+chat.ID+"/messages?limit=10", nil, &page))
	assert.Len(t, page.Data, 4, "two inputs and two replies")

	var chats []models.Chat
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, "/agents/talk/chats", nil, &chats))
	require.Len(t, chats, 1)
	assert.Equal(t, 2, chats[0].Rounds)

	require.Equal(t, http.StatusNoContent, c.do(http.MethodDelete, "/agents/talk/chats/"+chat.ID, nil, nil))
	var e apiError
	assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, "/agents/talk/chats/"+chat.ID+"/messages", nil, &e))
	assert.Equal(t, "ChatNotFound", e.Error)
}

func TestMessageValidation(t *testing.T) {
	c := newLocal(t, &fakellm.Model{})
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/agents", map[string]any{"id": "val"}, nil))
	var chat models.Chat
	require.Equal(t, http.StatusOK, c.do(http.MethodPost, "/agents/val/chats", nil, &chat))
	var e apiError
	assert.Equal(t, http.StatusUnprocessableEntity, c.do(http.MethodPost, "/agents/val/chats/"+chat.ID+"/messages",
		map[string]any{"message": ""}, &e))
	assert.Equal(t, "ValidationError", e.Error)
	assert.Equal(t, http.StatusUnprocessableEntity, c.do(http.MethodGet, "/agents/val/chats/"+chat.ID+"/messages?limit=0", nil, &e))
}

func TestMessageLengthCountsCharacters(t *testing.T) {
	for _, char := range []string{"a", "中", "🌍"} {
		maximum := strings.Repeat(char, maxMessageLen)
		assert.NoError(t, (&messageRequest{Message: maximum}).validate())
		assert.Error(t, (&messageRequest{Message: maximum + char}).validate())
	}
}

func TestChatTitleValidation(t *testing.T) {
	c := newLocal(t, &fakellm.Model{})
	const path = "/agents/title/chats"
	require.Equal(t, http.StatusCreated, c.do(http.MethodPost, "/agents", map[string]any{"id": "title"}, nil))
	assert.Equal(t, http.StatusUnprocessableEntity, c.do(http.MethodPost, path, map[string]any{
		"first_message": strings.Repeat("中", maxMessageLen+1),
	}, nil))
	var chat models.Chat
	require.Equal(t, http.StatusOK, c.do(http.MethodPost, path, map[string]any{"first_message": "原始标题"}, &chat))
	for _, body := range []map[string]any{{}, {"summary": nil}, {"summary": strings.Repeat("中", 501)}} {
		assert.Equal(t, http.StatusUnprocessableEntity, c.do(http.MethodPatch, path+"/"+chat.ID, body, nil))
	}
	var chats []models.Chat
	require.Equal(t, http.StatusOK, c.do(http.MethodGet, path, nil, &chats))
	require.Len(t, chats, 1)
	assert.Equal(t, "原始标题", chats[0].Summary)
	for _, summary := range []string{strings.Repeat("中", 500), ""} {
		require.Equal(t, http.StatusOK, c.do(http.MethodPatch, path+"/"+chat.ID, map[string]any{"summary": summary}, &chat))
		assert.Equal(t, summary, chat.Summary)
	}
}
