package tracing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"charm.land/fantasy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/crestalnetwork/intentkit/server/internal/fakellm"
	"github.com/crestalnetwork/intentkit/server/llm"
)

func record(t *testing.T) func() []sdktrace.ReadOnlySpan {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	enabled.Store(true)
	t.Cleanup(func() { enabled.Store(false); capture.Store(false) })
	return rec.Ended
}

func attrs(s sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range s.Attributes() {
		m[kv.Key] = kv.Value
	}
	return m
}

func TestDisabledIsPassThrough(t *testing.T) {
	enabled.Store(false)
	ctx, span := StartRun(context.Background(), Run{Name: "x"})
	assert.Nil(t, span)
	span.End("out", nil) // nil-safe
	fm := &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart { return fakellm.TextParts("hi") }}
	lm := WrapModel(fm, &llm.ModelInfo{ID: "fake"})
	stream, err := lm.Stream(ctx, fantasy.Call{})
	require.NoError(t, err)
	n := 0
	for range stream {
		n++
	}
	assert.Equal(t, 4, n)
}

func TestRunGenerationAndTool(t *testing.T) {
	ended := record(t)
	ctx, run := StartRun(context.Background(), Run{
		Name: "Agent", SessionID: "a-c", UserID: "u", Tags: []string{"local", "web"}, Input: "hello", Root: true,
		Metadata: map[string]string{"agent_id": "a"},
	})
	fm := &fakellm.Model{Script: func(int, fantasy.Call) []fantasy.StreamPart {
		parts := fakellm.TextParts("answer")
		parts[3].Usage = fantasy.Usage{InputTokens: 60, CacheReadTokens: 40, OutputTokens: 7}
		return parts
	}}
	// Per-million prices: 60 fresh input, 40 cached, 7 output tokens.
	cachedPrice := decimal.NewFromInt(500)
	lm := WrapModel(fm, &llm.ModelInfo{ID: "fake", InputPrice: decimal.NewFromInt(1000),
		CachedInputPrice: &cachedPrice, OutputPrice: decimal.NewFromInt(2000)})
	stream, err := lm.Stream(ctx, fantasy.Call{Prompt: fantasy.Prompt{
		fantasy.NewSystemMessage("sys"),
		{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{
			fantasy.TextPart{Text: "look"}, fantasy.FilePart{MediaType: "image/png", Data: make([]byte, 1000)},
		}},
	}})
	require.NoError(t, err)
	for range stream {
	}
	_, end := StartTool(ctx, "echo", `{"m":1}`)
	end("tool out", errors.New("bad"))
	run.End("answer", nil)

	spans := ended()
	require.Len(t, spans, 3)
	gen, tool, root := attrs(spans[0]), attrs(spans[1]), attrs(spans[2])

	assert.Equal(t, "chat", gen["gen_ai.operation.name"].AsString())
	assert.Equal(t, "agent", gen["intentkit.llm.purpose"].AsString())
	assert.EqualValues(t, 100, gen["gen_ai.usage.input_tokens"].AsInt64())
	assert.EqualValues(t, 40, gen["gen_ai.usage.cache_read.input_tokens"].AsInt64())
	assert.EqualValues(t, 7, gen["gen_ai.usage.output_tokens"].AsInt64())
	assert.InDelta(t, 0.094, gen["operation.cost"].AsFloat64(), 0.000001)
	assert.NotContains(t, gen, attribute.Key("intentkit.prompt"))
	assert.NotContains(t, gen, attribute.Key("intentkit.response"))
	assert.Equal(t, "echo", tool["gen_ai.tool.name"].AsString())
	assert.Equal(t, codes.Error, spans[1].Status().Code)
	for _, s := range []map[attribute.Key]attribute.Value{gen, tool, root} {
		assert.Equal(t, []string{"local", "web"}, s["intentkit.tags"].AsStringSlice())
		assert.Equal(t, "a", s["intentkit.agent_id"].AsString())
		assert.Equal(t, "a-c", s["session.id"].AsString())
		assert.Equal(t, "u", s["user.id"].AsString())
	}
	assert.InDelta(t, 0.4, root["intentkit.cache_hit_rate"].AsFloat64(), 0.000001)
	assert.True(t, root["intentkit.run.root"].AsBool())
	assert.Equal(t, spans[2].SpanContext().TraceID(), spans[0].SpanContext().TraceID(), "one trace per run")
	assert.EqualValues(t, 100, run.info.input.Load())
	assert.EqualValues(t, 40, run.info.cached.Load())
}

func TestGenerationPurpose(t *testing.T) {
	ended := record(t)
	lm := WrapModel(&fakellm.Model{Text: "private result"}, &llm.ModelInfo{ID: "fake"})
	for _, purpose := range []GenerationPurpose{PurposeCompaction, PurposeMemory, PurposeWebpage, PurposeTitle, PurposeAvatar, ""} {
		ctx := t.Context()
		if purpose != "" {
			ctx = WithPurpose(ctx, purpose)
		} else {
			purpose = "other"
		}
		_, err := lm.Generate(ctx, fantasy.Call{Prompt: fantasy.Prompt{fantasy.NewUserMessage("private input")}})
		require.NoError(t, err)
		spans := ended()
		gen := attrs(spans[len(spans)-1])
		assert.Equal(t, string(purpose), gen["intentkit.llm.purpose"].AsString())
		assert.NotContains(t, gen, attribute.Key("intentkit.prompt"))
		assert.NotContains(t, gen, attribute.Key("intentkit.response"))
	}
}

type partialModel struct{ fantasy.LanguageModel }

func (partialModel) Generate(context.Context, fantasy.Call) (*fantasy.Response, error) {
	return &fantasy.Response{
		Content:      fantasy.ResponseContent{fantasy.TextContent{Text: "partial"}},
		Usage:        fantasy.Usage{InputTokens: 123, OutputTokens: 45},
		FinishReason: fantasy.FinishReasonLength,
	}, nil
}

func TestTruncatedGenerationRecordsUsage(t *testing.T) {
	ended := record(t)
	lm := WrapModel(partialModel{}, &llm.ModelInfo{ID: "fake"})
	resp, err := lm.Generate(WithPurpose(t.Context(), PurposeCompaction), fantasy.Call{})
	require.NoError(t, err, "instrumentation must preserve the provider response")
	require.Error(t, llm.CheckCompletion(resp))
	spans := ended()
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Error, spans[0].Status().Code)
	gen := attrs(spans[0])
	assert.EqualValues(t, 123, gen["gen_ai.usage.input_tokens"].AsInt64())
	assert.EqualValues(t, 45, gen["gen_ai.usage.output_tokens"].AsInt64())
	assert.NotContains(t, gen, attribute.Key("intentkit.response"))
}

func TestMemoryStats(t *testing.T) {
	ended := record(t)
	capture.Store(true)
	ctx, finish := StartTool(t.Context(), "record_memory", "private-claim")
	stats := MemoryStats{
		ClaimClipped: true, ContinuationSaved: true, Outcome: "saved", Entries: 50, PromptChars: 7300,
	}
	stats.Record(ctx)
	finish("private-evidence", nil)
	require.Len(t, ended(), 1)
	data := attrs(ended()[0])
	assert.True(t, data["intentkit.memory.claim_clipped"].AsBool())
	assert.True(t, data["intentkit.memory.continuation_saved"].AsBool())
	assert.False(t, data["intentkit.memory.evidence_clipped"].AsBool())
	assert.Equal(t, "saved", data["intentkit.memory.synthesis"].AsString())
	assert.EqualValues(t, 50, data["intentkit.memory.entries"].AsInt64())
	assert.EqualValues(t, 7300, data["intentkit.memory.prompt_chars"].AsInt64())
	for _, value := range data {
		assert.NotContains(t, value.AsString(), "private-")
	}
}

func TestWebpageStats(t *testing.T) {
	ended := record(t)
	capture.Store(true)
	ctx, finish := StartTool(t.Context(), "reader", "private-input")
	stats := WebpageStats{
		Direct: 10 * time.Millisecond, DirectStatus: 403, Wait: time.Second,
		Render: 5 * time.Second, Attempts: 2, RateLimits: 1,
		Clean: 120 * time.Millisecond, Cleanup: "generated", SourceBytes: 110000, CleanupInputBytes: 100000,
	}
	stats.Record(ctx)
	finish("private-output", nil)
	require.Len(t, ended(), 1)
	data := attrs(ended()[0])
	assert.EqualValues(t, 10, data["intentkit.webpage.direct_ms"].AsInt64())
	assert.EqualValues(t, 403, data["intentkit.webpage.direct_status"].AsInt64())
	assert.EqualValues(t, 1000, data["intentkit.webpage.wait_ms"].AsInt64())
	assert.EqualValues(t, 5000, data["intentkit.webpage.render_ms"].AsInt64())
	assert.EqualValues(t, 2, data["intentkit.webpage.attempts"].AsInt64())
	assert.EqualValues(t, 1, data["intentkit.webpage.rate_limits"].AsInt64())
	assert.Equal(t, "generated", data["intentkit.webpage.cleanup"].AsString())
	assert.EqualValues(t, 120, data["intentkit.webpage.cleanup_ms"].AsInt64())
	assert.EqualValues(t, 110000, data["intentkit.webpage.source_bytes"].AsInt64())
	assert.EqualValues(t, 100000, data["intentkit.webpage.cleanup_input_bytes"].AsInt64())
	for _, value := range data {
		assert.NotContains(t, value.AsString(), "private-")
	}
}

func TestCancelledRunsDoNotLookLikeProviderFailures(t *testing.T) {
	ended := record(t)
	_, run := StartRun(t.Context(), Run{})
	run.End("", context.Canceled)
	_, timeout := StartTool(t.Context(), "read", "")
	timeout("", context.DeadlineExceeded)
	spans := ended()
	require.Len(t, spans, 2)
	assert.True(t, attrs(spans[0])["intentkit.cancelled"].AsBool())
	assert.False(t, attrs(spans[0])["intentkit.run.root"].AsBool())
	assert.Equal(t, codes.Unset, spans[0].Status().Code)
	assert.Equal(t, codes.Error, spans[1].Status().Code)
}

func TestSubAgentRunInheritsTrace(t *testing.T) {
	ended := record(t)
	ctx, lead := StartRun(context.Background(), Run{
		Name: "Lead", SessionID: "l-c", UserID: "u", Tags: []string{"web"}, Root: true,
		Metadata: map[string]string{"agent_id": "lead"},
	})
	toolCtx, endTool := StartTool(ctx, "call_agent", "{}")
	subCtx, sub := StartRun(toolCtx, Run{
		Name: "Helper", SessionID: "h-c", Tags: []string{"subagent"},
		Metadata: map[string]string{"agent_id": "helper"},
	})
	_, endInner := StartTool(subCtx, "echo", "{}")
	endInner("ok", nil)
	sub.End("done", nil)
	endTool("done", nil)
	lead.End("done", nil)

	spans := ended()
	require.Len(t, spans, 4)
	inner, helper := attrs(spans[0]), attrs(spans[1])
	for _, s := range []map[attribute.Key]attribute.Value{inner, helper} {
		assert.Equal(t, "helper", s["intentkit.agent_id"].AsString())
		assert.Equal(t, "h-c", s["session.id"].AsString())
		assert.NotContains(t, s, attribute.Key("user.id"))
	}
	assert.Equal(t, spans[3].SpanContext().TraceID(), spans[0].SpanContext().TraceID())
	assert.Equal(t, spans[2].SpanContext(), spans[1].Parent())
}
