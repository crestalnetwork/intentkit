package tracing

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/fantasy"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/crestalnetwork/intentkit/server/llm"
)

// GenerationPurpose distinguishes work sharing the same model in cost
// reports. Use fixed labels only, never a prompt, URL or conversation ID.
type GenerationPurpose string

const (
	PurposeCompaction GenerationPurpose = "compaction"
	PurposeMemory     GenerationPurpose = "memory"
	PurposeWebpage    GenerationPurpose = "webpage"
	PurposeTitle      GenerationPurpose = "title"
	PurposeAvatar     GenerationPurpose = "avatar_prompt"
)

type purposeKey struct{}

// WithPurpose labels a non-streaming model call for aggregate reporting.
func WithPurpose(ctx context.Context, purpose GenerationPurpose) context.Context {
	if !Enabled() {
		return ctx
	}
	return context.WithValue(ctx, purposeKey{}, purpose)
}

// WrapModel records every call of lm as a generation observation. The
// wrapper is cheap when tracing is disabled: it checks Enabled per call.
func WrapModel(lm fantasy.LanguageModel, info *llm.ModelInfo) fantasy.LanguageModel {
	return &model{LanguageModel: lm, id: info.ID, info: info}
}

type model struct {
	fantasy.LanguageModel
	id   string
	info *llm.ModelInfo
}

func (m *model) start(ctx context.Context, call fantasy.Call, purpose GenerationPurpose) (context.Context, trace.Span) {
	attrs := append([]attribute.KeyValue{
		attribute.String("intentkit.llm.purpose", string(purpose)),
		attribute.String("gen_ai.operation.name", "chat"),
		attribute.String("gen_ai.provider.name", string(m.info.Provider)),
		attribute.String("gen_ai.request.model", m.id),
	}, spanAttrs(ctx)...)
	if capture.Load() {
		attrs = append(attrs, attribute.String("intentkit.prompt", scrub(promptInput(call.Prompt))))
	}
	return tracer().Start(ctx, "generation "+m.id, trace.WithAttributes(attrs...))
}

func (m *model) finish(ctx context.Context, span trace.Span, output string, u fantasy.Usage, err error) {
	n := m.info.NormalizeUsage(u)
	cached, input := n.CachedInputTokens, n.InputTokens
	cost := m.info.CostUSD(input, u.OutputTokens, cached).InexactFloat64()
	span.SetAttributes(
		attribute.Int64("gen_ai.usage.input_tokens", input),
		attribute.Int64("gen_ai.usage.cache_read.input_tokens", cached),
		attribute.Int64("gen_ai.usage.output_tokens", u.OutputTokens),
		attribute.Float64("operation.cost", cost),
	)
	if capture.Load() {
		span.SetAttributes(attribute.String("intentkit.response", scrub(output)))
	}
	status(span, err)
	if info, ok := ctx.Value(runKey{}).(*runInfo); ok {
		info.input.Add(input)
		info.cached.Add(cached)
	}
	span.End()
}

// Generate implements fantasy.LanguageModel.
func (m *model) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	if !Enabled() {
		return m.LanguageModel.Generate(ctx, call)
	}
	purpose, _ := ctx.Value(purposeKey{}).(GenerationPurpose)
	if purpose == "" {
		purpose = "other"
	}
	ctx, span := m.start(ctx, call, purpose)
	resp, err := m.LanguageModel.Generate(ctx, call)
	var out string
	var u fantasy.Usage
	if resp != nil {
		u = resp.Usage
		if capture.Load() {
			out = llm.ResponseText(resp.Content)
		}
	}
	spanErr := err
	if spanErr == nil {
		spanErr = llm.CheckCompletion(resp)
	}
	m.finish(ctx, span, out, u, spanErr)
	return resp, err
}

// Stream implements fantasy.LanguageModel.
func (m *model) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	if !Enabled() {
		return m.LanguageModel.Stream(ctx, call)
	}
	sctx, span := m.start(ctx, call, "agent")
	started := time.Now()
	inner, err := m.LanguageModel.Stream(sctx, call)
	if err != nil {
		m.finish(sctx, span, "", fantasy.Usage{}, err)
		return nil, err
	}
	return func(yield func(fantasy.StreamPart) bool) {
		var text strings.Builder
		first := true
		var usage fantasy.Usage
		var serr error
		defer func() {
			m.finish(sctx, span, text.String(), usage, serr)
		}()
		for p := range inner {
			switch p.Type {
			case fantasy.StreamPartTypeTextDelta:
				if first {
					span.SetAttributes(attribute.Float64("gen_ai.response.time_to_first_chunk", time.Since(started).Seconds()))
					first = false
				}
				if capture.Load() && text.Len() < maxPayload {
					text.WriteString(p.Delta)
				}
			case fantasy.StreamPartTypeFinish:
				usage = p.Usage
			case fantasy.StreamPartTypeError:
				serr = p.Error
			}
			if !yield(p) {
				return
			}
		}
	}, nil
}

// maxPromptInput bounds a generation's recorded input: the prompt is the
// whole history, re-sent every step, so it is rendered newest first until
// the budget is spent (the system prompt and older turns are elided).
const maxPromptInput = 32 << 10

func promptInput(p fantasy.Prompt) string {
	start := len(p)
	size := 0
	for start > 0 {
		b := len(jsonString(promptView(p[start-1 : start])))
		if size+b > maxPromptInput && start < len(p) {
			break
		}
		size += b
		start--
	}
	view := promptView(p[start:])
	if start > 0 {
		view = append([]map[string]any{{"role": "note", "content": fmt.Sprintf("%d earlier messages omitted", start)}}, view...)
	}
	return truncate(jsonString(view), maxPromptInput)
}

// promptView renders a prompt for display, without media bytes and
// provider options.
func promptView(p fantasy.Prompt) []map[string]any {
	out := make([]map[string]any, 0, len(p))
	for _, msg := range p {
		var parts []any
		for _, part := range msg.Content {
			switch v := part.(type) {
			case fantasy.TextPart:
				parts = append(parts, v.Text)
			case fantasy.FilePart:
				parts = append(parts, map[string]any{"file": v.MediaType, "bytes": len(v.Data)})
			}
		}
		if len(parts) == 1 {
			if s, ok := parts[0].(string); ok {
				out = append(out, map[string]any{"role": msg.Role, "content": s})
				continue
			}
		}
		out = append(out, map[string]any{"role": msg.Role, "content": parts})
	}
	return out
}
