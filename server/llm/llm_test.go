package llm

import (
	"testing"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/openrouter"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/config"
)

func allConfigured() *config.LLM {
	return &config.LLM{
		OpenAIAPIKey: "k", GoogleAPIKey: "k", DeepSeekAPIKey: "k", XAIAPIKey: "k",
		OpenRouterAPIKey: "k", MiniMaxAPIKey: "k", MiMoAPIKey: "k",
	}
}

func TestLoadCatalog(t *testing.T) {
	c, err := LoadCatalog(allConfigured())
	require.NoError(t, err)
	require.NotEmpty(t, c.All())
	for _, m := range c.All() {
		assert.NotEmpty(t, m.APIID, m.ID)
		assert.Positive(t, m.ContextLength, m.ID)
		assert.True(t, m.InputPrice.GreaterThanOrEqual(decimal.Zero), m.ID)
	}

	// Only configured providers are loaded.
	c2, err := LoadCatalog(&config.LLM{DeepSeekAPIKey: "k"})
	require.NoError(t, err)
	for _, m := range c2.All() {
		assert.Equal(t, ProviderDeepSeek, m.Provider)
	}
}

func TestCatalogResolve(t *testing.T) {
	c, err := LoadCatalog(allConfigured())
	require.NoError(t, err)

	m, err := c.Get("deepseek-flash")
	require.NoError(t, err)
	assert.Equal(t, ProviderDeepSeek, m.Provider, "native provider preferred over OpenRouter")

	// Composite key, api id and legacy id all resolve.
	_, err = c.Get("deepseek:deepseek-flash")
	require.NoError(t, err)
	qwen, err := c.Get("qwen/qwen3.7-max")
	require.NoError(t, err)
	assert.Equal(t, "qwen/qwen-max", qwen.ID)
	assert.Equal(t, "qwen/qwen-max", c.Resolve("qwen/qwen3.8-max-0902"))
	assert.Equal(t, "minimax-flash", c.Resolve("MiniMax-M3.1-Flash"))
	assert.Equal(t, "gemini-pro", c.Resolve("gemini-3.1-pro-preview-customtools"), "retired api id routes via legacy_ids")
	assert.Equal(t, "moonshotai/kimi", c.Resolve("~moonshotai/kimi-latest"))
	assert.Equal(t, "unknown-model", c.Resolve("unknown-model"))

	_, err = c.Get("unknown-model")
	var nf ErrModelNotFound
	require.ErrorAs(t, err, &nf)
}

func TestBuildIndexLegacyNeverShadowsLive(t *testing.T) {
	models := map[string]*ModelInfo{
		"openrouter:a/live": {ID: "a/live", APIID: "a/live", Provider: ProviderOpenRouter},
		"openrouter:b/new":  {ID: "b/new", APIID: "b/new", Provider: ProviderOpenRouter, LegacyIDs: []string{"a/live", "c/old"}},
	}
	c, err := newCatalog(models, models)
	require.NoError(t, err)
	m, err := c.Get("a/live")
	require.NoError(t, err)
	assert.Equal(t, "a/live", m.ID)
	m, err = c.Get("old")
	require.NoError(t, err)
	assert.Equal(t, "b/new", m.ID)
}

func TestResolveEffort(t *testing.T) {
	m := &ModelInfo{ReasoningEffort: EffortHigh, ReasoningLevels: []Effort{EffortNone, EffortHigh}}
	assert.Equal(t, EffortHigh, m.ResolveEffort(""))

	m = &ModelInfo{ReasoningEffort: EffortHigh}
	assert.Equal(t, EffortMinimal, m.ResolveEffort(EffortMinimal), "no levels passes through")
	assert.Equal(t, EffortHigh, m.ResolveEffort(""))

	m = &ModelInfo{ReasoningLevels: []Effort{EffortLow, EffortMedium, EffortHigh}}
	assert.Equal(t, EffortLow, m.ResolveEffort(EffortNone))
	assert.Equal(t, EffortLow, m.ResolveEffort(EffortMinimal))
	assert.Equal(t, EffortHigh, m.ResolveEffort(EffortMax))

	m = &ModelInfo{ReasoningLevels: []Effort{EffortNone, EffortHigh, EffortMax}}
	assert.Equal(t, EffortHigh, m.ResolveEffort(EffortLow))
	assert.Equal(t, EffortMax, m.ResolveEffort(EffortXHigh))
	assert.Equal(t, EffortNone, m.ResolveEffort(EffortNone))

	m = &ModelInfo{ReasoningEffort: EffortHigh, ReasoningLevels: []Effort{EffortLow, EffortHigh, EffortMax}}
	assert.Equal(t, EffortLow, m.ResolveEffort(EffortNone))
	assert.Equal(t, EffortLow, m.ResolveEffort(EffortMinimal))
	assert.Equal(t, EffortHigh, m.ResolveEffort(EffortMedium), "ties round up")
	assert.Equal(t, EffortMax, m.ResolveEffort(EffortXHigh))
	assert.Equal(t, EffortHigh, m.ResolveEffort(""))

	m = &ModelInfo{ReasoningEffort: EffortMax, ReasoningLevels: []Effort{EffortMax}}
	for _, e := range append(effortScale, "") {
		assert.Equal(t, EffortMax, m.ResolveEffort(e))
	}
}

func TestPickersOnMiniMaxOnly(t *testing.T) {
	c, err := LoadCatalog(&config.LLM{MiniMaxAPIKey: "k"})
	require.NoError(t, err)
	for _, m := range []*ModelInfo{c.PickSummarize(), c.PickLite(), c.PickFastest(), c.PickLongContext()} {
		assert.Equal(t, "minimax-flash", m.ID, "cheap roles take M3.1 Flash")
	}
	assert.Equal(t, "minimax", c.PickDefault().ID)
	assert.Equal(t, "minimax", c.PickSmartest().ID)
}

func TestCompressThresholds(t *testing.T) {
	m := &ModelInfo{ContextLength: 200_000}
	cold, warm, hot := m.CompressThresholds()
	assert.Equal(t, []int{20_000, 100_000, 160_000}, []int{cold, warm, hot})

	m = &ModelInfo{ContextLength: 30_000}
	cold, warm, hot = m.CompressThresholds()
	assert.Equal(t, []int{15_000, 15_000, 24_000}, []int{cold, warm, hot})

	m = &ModelInfo{ContextLength: 200_000, CompressCold: 5_000, CompressWarm: 300_000, CompressHot: 150_000}
	cold, warm, hot = m.CompressThresholds()
	assert.Equal(t, []int{5_000, 150_000, 150_000}, []int{cold, warm, hot})
}

func TestCostUSD(t *testing.T) {
	cached := decimal.RequireFromString("0.25")
	m := &ModelInfo{InputPrice: decimal.NewFromInt(2), CachedInputPrice: &cached, OutputPrice: decimal.NewFromInt(6)}
	// 600k fresh input * 2 + 400k cached * 0.25 + 100k output * 6 = 1.2 + 0.1 + 0.6
	assert.Equal(t, "1.9", m.CostUSD(1_000_000, 100_000, 400_000).String())
	// cached clamps to input total
	assert.Equal(t, "0.25", m.CostUSD(1_000_000, 0, 5_000_000).String())
	m.CachedInputPrice = nil
	assert.Equal(t, "2", m.CostUSD(1_000_000, 0, 400_000).String())
}

func TestCompletedText(t *testing.T) {
	text, err := CompletedText(nil)
	require.Error(t, err)
	assert.Empty(t, text)
	content := fantasy.ResponseContent{fantasy.TextContent{Text: "a"}, fantasy.TextContent{Text: "b"}}
	for _, reason := range []fantasy.FinishReason{fantasy.FinishReasonStop, fantasy.FinishReasonUnknown, ""} {
		text, err = CompletedText(&fantasy.Response{Content: content, FinishReason: reason})
		require.NoError(t, err)
		assert.Equal(t, "ab", text)
	}
	for _, reason := range []fantasy.FinishReason{fantasy.FinishReasonLength, fantasy.FinishReasonContentFilter, fantasy.FinishReasonError, fantasy.FinishReasonToolCalls, fantasy.FinishReasonOther} {
		text, err = CompletedText(&fantasy.Response{Content: content, FinishReason: reason})
		require.Error(t, err, reason)
		assert.Empty(t, text)
	}
}

func TestConversationSettings(t *testing.T) {
	openAI := &ModelInfo{Provider: ProviderOpenAI}
	key := func(team, agent, chat string) string {
		s := openAI.ConversationSettings(EffortNone, team, agent, chat)
		opts := s.ProviderOptions[openai.Name].(*openai.ResponsesProviderOptions)
		require.NotNil(t, opts.PromptCacheKey)
		return *opts.PromptCacheKey
	}
	id := key("team", "a-b", "c")
	assert.Regexp(t, "^[0-9a-f]{64}$", id)
	assert.Equal(t, id, key("team", "a-b", "c"))
	assert.NotEqual(t, id, key("another", "a-b", "c"))
	assert.NotEqual(t, id, key("team", "a", "b-c"))
	assert.NotEqual(t, id, key("team-a", "b", "c"))
	for _, p := range []Provider{ProviderOpenCodeGo, ProviderOpenCodeGoResponses, ProviderOpenCodeGoAnthropic} {
		m := &ModelInfo{Provider: p, BYOK: BYOKOpenCodeGo}
		s := m.ConversationSettings(EffortNone, "team", "a-b", "c")
		assert.Equal(t, id, s.Headers[openCodeSessionHeader])
		if p == ProviderOpenCodeGoResponses {
			assert.Equal(t, id, *s.ProviderOptions[openai.Name].(*openai.ResponsesProviderOptions).PromptCacheKey)
		}
	}
	other := &ModelInfo{Provider: ProviderOpenRouter}
	assert.Equal(t, other.CallSettings("", ""), other.ConversationSettings("", "team", "a-b", "c"))
}

func TestCallSettings(t *testing.T) {
	or := &ModelInfo{Provider: ProviderOpenRouter, OriginProvider: "alibaba", ReasoningLevels: []Effort{EffortNone, EffortHigh}}
	s := or.CallSettings(EffortNone, "")
	opts := s.ProviderOptions[openrouter.Name].(*openrouter.ProviderOptions)
	assert.Equal(t, openrouter.ReasoningEffort("none"), *opts.Reasoning.Effort, "none forwarded to OpenRouter")
	assert.Equal(t, []string{"alibaba"}, opts.Provider.Order)
	assert.False(t, *opts.Provider.AllowFallbacks)

	oa := &ModelInfo{Provider: ProviderOpenAI}
	s = oa.CallSettings(EffortNone, "thread-1")
	oopts := s.ProviderOptions[openai.Name].(*openai.ResponsesProviderOptions)
	assert.Equal(t, openai.ReasoningEffortNone, *oopts.ReasoningEffort, "OpenAI gets explicit none")
	assert.Empty(t, oopts.Include)
	assert.Equal(t, "thread-1", *oopts.PromptCacheKey)

	xai := &ModelInfo{Provider: ProviderXAI, ReasoningLevels: []Effort{EffortLow, EffortMedium, EffortHigh}}
	s = xai.CallSettings(EffortNone, "")
	xopts := s.ProviderOptions[openai.Name].(*openai.ResponsesProviderOptions)
	assert.Equal(t, openai.ReasoningEffortLow, *xopts.ReasoningEffort, "xAI never gets none")
	assert.Same(t, xopts, s.ProviderOptions["xai"])

	ds := &ModelInfo{Provider: ProviderDeepSeek, ReasoningLevels: []Effort{EffortNone, EffortHigh, EffortMax}}
	s = ds.CallSettings(EffortMedium, "")
	dopts := s.ProviderOptions["deepseek"].(*openaicompat.ProviderOptions)
	assert.Equal(t, map[string]any{"type": "enabled"}, dopts.ExtraBody["thinking"])
	assert.Equal(t, "high", dopts.ExtraBody["reasoning_effort"])
	s = ds.CallSettings(EffortNone, "")
	dopts = s.ProviderOptions["deepseek"].(*openaicompat.ProviderOptions)
	assert.Equal(t, map[string]any{"type": "disabled"}, dopts.ExtraBody["thinking"])

	g := &ModelInfo{Provider: ProviderGoogle, ReasoningLevels: []Effort{EffortMinimal, EffortLow, EffortMedium, EffortHigh}}
	s = g.CallSettings(EffortMedium, "")
	gopts := s.ProviderOptions[google.Name].(*google.ProviderOptions)
	assert.Equal(t, "MEDIUM", *gopts.ThinkingConfig.ThinkingLevel)

	mm := &ModelInfo{Provider: ProviderMiniMax, OutputLength: 1000, ReasoningLevels: []Effort{EffortNone, EffortHigh}}
	s = mm.CallSettings(EffortNone, "")
	require.NotNil(t, s.MaxOutputTokens)
	assert.EqualValues(t, 1000, *s.MaxOutputTokens)
	mopts := s.ProviderOptions["minimax"].(*anthropic.ProviderOptions)
	assert.Equal(t, map[string]any{"type": "disabled"}, mopts.ExtraBody["thinking"])
	assert.Nil(t, mopts.Effort, "on/off MiniMax models take no graded effort")
	s = mm.CallSettings(EffortMedium, "")
	mopts = s.ProviderOptions["minimax"].(*anthropic.ProviderOptions)
	assert.Equal(t, map[string]any{"type": "adaptive"}, mopts.ExtraBody["thinking"])

	// Graded MiniMax models always think and get output_config.effort.
	mf := &ModelInfo{Provider: ProviderMiniMax, OutputLength: 1000, ReasoningLevels: []Effort{EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax}}
	s = mf.CallSettings(EffortNone, "")
	mopts = s.ProviderOptions["minimax"].(*anthropic.ProviderOptions)
	require.NotNil(t, mopts.Effort)
	assert.Equal(t, anthropic.EffortLow, *mopts.Effort, "none clamps to the weakest level")
	assert.Nil(t, mopts.ExtraBody)
	s = mf.CallSettings(EffortXHigh, "")
	assert.Equal(t, anthropic.EffortXHigh, *s.ProviderOptions["minimax"].(*anthropic.ProviderOptions).Effort)
}

func TestNormalizeUsageByProvider(t *testing.T) {
	u := fantasy.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 40, CacheCreationTokens: 5}
	openai := (&ModelInfo{Provider: ProviderOpenAI}).NormalizeUsage(u)
	if openai.InputTokens != 145 || openai.CachedInputTokens != 40 {
		t.Fatalf("openai: %+v", openai)
	}
	// Gemini's prompt count already includes the cached part.
	google := (&ModelInfo{Provider: ProviderGoogle}).NormalizeUsage(fantasy.Usage{InputTokens: 100, CacheReadTokens: 40})
	if google.InputTokens != 100 || google.CachedInputTokens != 40 {
		t.Fatalf("google: %+v", google)
	}
}

func TestCacheBreakpoints(t *testing.T) {
	assert.True(t, (&ModelInfo{Provider: ProviderAnthropicCompatible}).CacheBreakpoints())
	assert.True(t, (&ModelInfo{Provider: ProviderOpenRouter, OriginProvider: "anthropic"}).CacheBreakpoints())
	assert.False(t, (&ModelInfo{Provider: ProviderOpenRouter, OriginProvider: "google-vertex/global"}).CacheBreakpoints())
	assert.False(t, (&ModelInfo{Provider: ProviderOpenAI}).CacheBreakpoints())
}
