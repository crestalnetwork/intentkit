package llm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/vercel"
	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
)

func TestBYOKRowsDeriveFromEveryEnabledRow(t *testing.T) {
	// No platform provider configured: BYOK rows still exist.
	c, err := LoadCatalog(&config.LLM{})
	require.NoError(t, err)
	assert.Empty(t, c.All())
	for _, p := range BYOKProviders {
		assert.NotEmpty(t, c.BYOKModels(p), p)
		for _, m := range c.BYOKModels(p) {
			assert.Equal(t, p, m.BYOK)
			assert.Equal(t, m, mustGet(t, c, m.ID), "rows resolve by their own id")
		}
	}

	sonnet := mustGet(t, c, "byok:anthropic:anthropic/claude-sonnet")
	assert.Equal(t, "claude-sonnet-5-5", sonnet.APIID)
	assert.Equal(t, ProviderAnthropic, sonnet.Provider)
	assert.Empty(t, sonnet.OriginProvider, "the OpenRouter pin stays on OpenRouter")
	assert.Equal(t, "Claude Sonnet 5.5", sonnet.Name)

	flash := mustGet(t, c, "byok:openrouter:google/gemini-flash")
	assert.Equal(t, ProviderOpenRouter, flash.Provider)
	assert.Equal(t, "google-vertex/global", flash.OriginProvider)
	assert.Equal(t, "~google/gemini-flash-latest", flash.APIID)

	assert.Equal(t, "gemini-3.8-flash", mustGet(t, c, "byok:gemini:gemini-flash").APIID)
	assert.Equal(t, ProviderOpenCodeGoAnthropic, mustGet(t, c, "byok:opencode_go:minimax/minimax").Provider)
	assert.Equal(t, ProviderOpenCodeGoResponses, mustGet(t, c, "byok:opencode_go:x-ai/grok").Provider)
	assert.Equal(t, ProviderOpenCodeGo, mustGet(t, c, "byok:opencode_go:z-ai/glm").Provider)
	assert.Equal(t, ProviderOpenCodeGo, mustGet(t, c, "byok:opencode_go:minimax/minimax-flash").Provider)

	// The base part resolves like a platform id (base name, api id).
	assert.Equal(t, "byok:openrouter:google/gemini-flash", c.Resolve("byok:openrouter:gemini-flash"))
	assert.Equal(t, "byok:openai:gpt-luna", c.Resolve("byok:openai:gpt-6-luna"))

	for _, id := range []string{"byok:vercel:openrouter/free", "byok:bogus:gpt-luna", "byok:openai", "byok:openai:"} {
		_, err := c.Get(id)
		require.ErrorAs(t, err, new(ErrModelNotFound), id)
		assert.Equal(t, id, c.Resolve(id))
	}
}

func mustGet(t *testing.T, c *Catalog, id string) *ModelInfo {
	t.Helper()
	m, err := c.Get(id)
	require.NoError(t, err, id)
	return m
}

func TestBYOKRouteYAML(t *testing.T) {
	var m ModelInfo
	require.NoError(t, yaml.Unmarshal([]byte(`byok: {vercel: "a/b", opencode_go: {id: "c", api: "anthropic"}}`), &m))
	assert.Equal(t, BYOKRoute{APIID: "a/b"}, m.BYOKRoutes[BYOKVercel])
	assert.Equal(t, BYOKRoute{APIID: "c", API: "anthropic"}, m.BYOKRoutes[BYOKOpenCodeGo])

	derive := func(p BYOKProvider, r BYOKRoute) error {
		m := &ModelInfo{ID: "x", Name: "x", ContextLength: 1, OutputLength: 1, BYOKRoutes: map[BYOKProvider]BYOKRoute{p: r}}
		_, err := deriveBYOK(map[string]*ModelInfo{m.Key(): m})
		return err
	}
	require.Error(t, derive(BYOKVercel, BYOKRoute{APIID: "a", API: "responses"}))
	require.Error(t, derive(BYOKOpenCodeGo, BYOKRoute{APIID: "a", API: "grpc"}))
	require.Error(t, derive("bogus", BYOKRoute{APIID: "a"}))
	require.Error(t, derive(BYOKVercel, BYOKRoute{}))
	require.NoError(t, derive(BYOKOpenCodeGo, BYOKRoute{APIID: "a", API: "chat"}))
}

func TestBYOKCallSettings(t *testing.T) {
	levels := []Effort{EffortNone, EffortMinimal, EffortLow, EffortHigh, EffortMax}
	row := func(p Provider) *ModelInfo {
		return &ModelInfo{ID: "m", Provider: p, OutputLength: 1000, ReasoningLevels: levels}
	}

	claude := row(ProviderAnthropic)
	s := claude.CallSettings(EffortMinimal, "")
	opts := s.ProviderOptions[anthropic.Name].(*anthropic.ProviderOptions)
	assert.Equal(t, anthropic.EffortLow, *opts.Effort, "Claude's scale starts at low")
	assert.Equal(t, int64(1000), *s.MaxOutputTokens)
	opts = claude.CallSettings(EffortNone, "").ProviderOptions[anthropic.Name].(*anthropic.ProviderOptions)
	assert.Nil(t, opts.Effort, "no effort, no thinking")
	assert.True(t, claude.CacheBreakpoints())

	gateway := row(ProviderVercel).CallSettings(EffortMax, "").ProviderOptions[vercel.Name].(*vercel.ProviderOptions)
	assert.Equal(t, vercel.ReasoningEffortXHigh, *gateway.Reasoning.Effort, "the gateway's scale stops at xhigh")
	assert.False(t, row(ProviderVercel).CacheBreakpoints())
	viaGateway := row(ProviderVercel)
	viaGateway.APIID = "anthropic/claude-sonnet-5.5"
	assert.True(t, viaGateway.CacheBreakpoints(), "the gateway forwards Claude's cache markers")

	chat := row(ProviderOpenCodeGo).CallSettings(EffortNone, "").ProviderOptions[openaicompat.Name].(*openaicompat.ProviderOptions)
	assert.Equal(t, map[string]any{"thinking": map[string]any{"type": "disabled"}}, chat.ExtraBody)

	responses := row(ProviderOpenCodeGoResponses).CallSettings(EffortHigh, "k").ProviderOptions[string(ProviderOpenCodeGoResponses)].(*openai.ResponsesProviderOptions)
	assert.Equal(t, openai.ReasoningEffort("high"), *responses.ReasoningEffort)

	s = row(ProviderOpenCodeGoAnthropic).CallSettings(EffortHigh, "")
	assert.Empty(t, s.ProviderOptions)
	assert.Equal(t, int64(1000), *s.MaxOutputTokens)

	// OpenCode Go rows send the conversation as the session; others don't.
	opencode := row(ProviderOpenCodeGo)
	opencode.BYOK = BYOKOpenCodeGo
	assert.Equal(t, map[string]string{"x-opencode-session": "agent-chat"}, opencode.CallSettings("", "agent-chat").Headers)
	assert.Empty(t, claude.CallSettings("", "agent-chat").Headers)
}

// TestBYOKOpenCodeGoProtocols runs one request per OpenCode Go protocol and
// checks each reaches its endpoint with the key, the model id and the
// conversation's session header.
func TestBYOKOpenCodeGoProtocols(t *testing.T) {
	type seen struct {
		path, auth, apiKey, session, model string
	}
	// The handler only records: assertions run on the test goroutine.
	var got []seen
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &req)
		got = append(got, seen{r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"),
			r.Header.Get(openCodeSessionHeader), req.Model})
		w.Header().Set("Content-Type", "application/json")
		var resp string
		switch r.URL.Path {
		case "/openai/v1/chat/completions":
			resp = `{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
		case "/openai/v1/responses":
			resp = `{"id":"r","object":"response","status":"completed","model":"m","output":[{"type":"message","id":"o","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
		case "/anthropic/v1/messages":
			resp = `{"id":"a","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write([]byte(resp))
	}))
	defer server.Close()
	old := openCodeGoBaseURL
	openCodeGoBaseURL = server.URL
	defer func() { openCodeGoBaseURL = old }()

	c, err := LoadCatalog(&config.LLM{})
	require.NoError(t, err)
	reg, err := NewRegistry(&config.LLM{}, c, server.Client())
	require.NoError(t, err)
	ctx := t.Context()
	for _, id := range []string{"byok:opencode_go:z-ai/glm", "byok:opencode_go:x-ai/grok", "byok:opencode_go:minimax/minimax"} {
		info := mustGet(t, c, id)
		_, err := reg.LanguageModel(ctx, info)
		require.Error(t, err, "BYOK rows need a key")
		lm, err := reg.BYOKLanguageModel(ctx, info, "team-key")
		require.NoError(t, err)
		settings := info.CallSettings(EffortNone, "agent-chat")
		resp, err := lm.Generate(ctx, fantasy.Call{
			Prompt:          fantasy.Prompt{fantasy.NewUserMessage("hi")},
			ProviderOptions: settings.ProviderOptions,
			// The Anthropic SDK requires streaming for the catalog's output
			// length; runs stream, this test generates.
			MaxOutputTokens: new(int64(1000)),
			Headers:         settings.Headers,
		})
		require.NoError(t, err, id)
		assert.Equal(t, "ok", ResponseText(resp.Content), id)
	}

	require.Len(t, got, 3)
	assert.Equal(t, seen{"/openai/v1/chat/completions", "Bearer team-key", "", "agent-chat", "glm-5.3"}, got[0])
	assert.Equal(t, seen{"/openai/v1/responses", "Bearer team-key", "", "agent-chat", "grok-4.7"}, got[1])
	assert.Equal(t, seen{"/anthropic/v1/messages", "", "team-key", "agent-chat", "minimax-m3"}, got[2])
}

func TestCheckBYOKKey(t *testing.T) {
	var headers http.Header
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers = r.Header.Clone()
		w.WriteHeader(status)
	}))
	defer server.Close()
	old := byokSpecs
	byokSpecs = slices.Clone(byokSpecs)
	for i := range byokSpecs {
		byokSpecs[i].checkURL = server.URL
	}
	defer func() { byokSpecs = old }()
	ctx, hc := t.Context(), server.Client()

	require.NoError(t, CheckBYOKKey(ctx, hc, BYOKOpenRouter, "k"))
	assert.Equal(t, "Bearer k", headers.Get("Authorization"))
	require.NoError(t, CheckBYOKKey(ctx, hc, BYOKAnthropic, "k"))
	assert.Equal(t, "k", headers.Get("X-Api-Key"))
	assert.Empty(t, headers.Get("Authorization"))
	require.NoError(t, CheckBYOKKey(ctx, hc, BYOKGemini, "k"))
	assert.Equal(t, "k", headers.Get("X-Goog-Api-Key"))
	require.NoError(t, CheckBYOKKey(ctx, hc, BYOKOpenCodeGo, "k"))
	assert.NotEmpty(t, headers.Get(openCodeSessionHeader), "OpenCode Go refuses requests without a session")

	status = http.StatusUnauthorized
	require.ErrorIs(t, CheckBYOKKey(ctx, hc, BYOKOpenAI, "k"), ErrBYOKKeyRejected)
	status = http.StatusForbidden
	require.ErrorIs(t, CheckBYOKKey(ctx, hc, BYOKGemini, "k"), ErrBYOKKeyRejected)
	err := CheckBYOKKey(ctx, hc, BYOKOpenAI, "k")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrBYOKKeyRejected, "a restricted OpenAI key may chat without listing models")
	status = http.StatusBadRequest
	require.ErrorIs(t, CheckBYOKKey(ctx, hc, BYOKGemini, "k"), ErrBYOKKeyRejected)
	err = CheckBYOKKey(ctx, hc, BYOKOpenAI, "k")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrBYOKKeyRejected, "only Gemini rejects keys with 400")
	status = http.StatusServiceUnavailable
	err = CheckBYOKKey(ctx, hc, BYOKVercel, "k")
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrBYOKKeyRejected, "an outage is inconclusive")
}
