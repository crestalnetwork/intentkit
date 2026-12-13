// Package tracing exports optional OTLP traces, logs and metrics.
package tracing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/crestalnetwork/intentkit/server/textutil"
)

var (
	enabled atomic.Bool
	capture atomic.Bool
)

func Enabled() bool { return enabled.Load() }

// Run describes an agent run for its trace.
type Run struct {
	Name      string
	SessionID string
	UserID    string
	Tags      []string
	Metadata  map[string]string
	Input     string
	// Root marks a user-facing run.
	Root bool
}

type runKey struct{}

type runInfo struct {
	attrs         []attribute.KeyValue
	input, cached atomic.Int64
}

func spanAttrs(ctx context.Context) []attribute.KeyValue {
	if info, ok := ctx.Value(runKey{}).(*runInfo); ok {
		return info.attrs
	}
	return nil
}

// Never export provider error bodies or raw SQL.
func status(span trace.Span, err error) {
	if errors.Is(err, context.Canceled) {
		span.SetAttributes(attribute.Bool("intentkit.cancelled", true))
		return
	}
	if err != nil {
		span.SetStatus(codes.Error, "")
		span.SetAttributes(attribute.String("error.type", fmt.Sprintf("%T", err)))
	}
}

// RunSpan is an active run trace.
type RunSpan struct {
	span trace.Span
	info *runInfo
}

// StartRun opens the run span. With tracing disabled it returns ctx and a
// nil span; RunSpan methods accept nil.
func StartRun(ctx context.Context, r Run) (context.Context, *RunSpan) {
	if !Enabled() {
		return ctx, nil
	}
	info := &runInfo{}
	// Identifiers such as app_id can come from the request even when
	// content capture is off. Filter them before child spans inherit them.
	info.attrs = []attribute.KeyValue{attribute.String("session.id", scrub(r.SessionID)), attribute.StringSlice("intentkit.tags", r.Tags)}
	if r.UserID != "" {
		info.attrs = append(info.attrs, attribute.String("user.id", scrub(r.UserID)))
	}
	for _, k := range slices.Sorted(maps.Keys(r.Metadata)) {
		info.attrs = append(info.attrs, attribute.String("intentkit."+k, scrub(r.Metadata[k])))
	}
	ctx, span := tracer().Start(ctx, "invoke_agent", trace.WithAttributes(info.attrs...))
	span.SetAttributes(attribute.String("gen_ai.operation.name", "invoke_agent"), attribute.Bool("intentkit.run.root", r.Root))
	if capture.Load() {
		span.SetAttributes(attribute.String("intentkit.input", scrub(r.Input)))
	}
	return context.WithValue(ctx, runKey{}, info), &RunSpan{span: span, info: info}
}

// End closes the run span with its final output.
func (s *RunSpan) End(output string, err error) {
	if s == nil {
		return
	}
	if capture.Load() {
		s.span.SetAttributes(attribute.String("intentkit.output", scrub(output)))
	}
	status(s.span, err)
	if in := s.info.input.Load(); in > 0 {
		s.span.SetAttributes(attribute.Float64("intentkit.cache_hit_rate", hitRate(s.info.cached.Load(), in)))
	}
	s.span.End()
}

func hitRate(cached, input int64) float64 {
	if input <= 0 {
		return 0
	}
	return float64(cached) / float64(input)
}

// Tool errors may carry a fixed diagnostic code. Never use error text, tool
// inputs or upstream response bodies as codes.
type codedToolError interface {
	error
	ToolErrorCode() string
}

// StartTool opens a tool observation; the returned func ends it.
func StartTool(ctx context.Context, name, input string) (context.Context, func(output string, err error)) {
	if !Enabled() {
		return ctx, func(string, error) {}
	}
	ctx, span := tracer().Start(ctx, "execute_tool "+name, trace.WithAttributes(spanAttrs(ctx)...))
	span.SetAttributes(attribute.String("gen_ai.operation.name", "execute_tool"), attribute.String("gen_ai.tool.name", name))
	// Tool arguments and results may contain credentials even when content capture is enabled.
	return ctx, func(_ string, err error) {
		status(span, err)
		if e, ok := errors.AsType[codedToolError](err); ok {
			span.SetAttributes(attribute.String("intentkit.tool.error_code", scrub(e.ToolErrorCode())))
		}
		span.End()
	}
}

// MemoryStats measures successful appends, including ones still awaiting
// synthesis. Never attach claims, evidence, source IDs or query terms.
type MemoryStats struct {
	ClaimClipped, EvidenceClipped, ContinuationSaved bool
	Outcome                                          string
	Entries, PromptChars                             int
}

// Record annotates the record_memory tool span.
func (m *MemoryStats) Record(ctx context.Context) {
	if !Enabled() {
		return
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Bool("intentkit.memory.claim_clipped", m.ClaimClipped),
		attribute.Bool("intentkit.memory.evidence_clipped", m.EvidenceClipped),
		attribute.Bool("intentkit.memory.continuation_saved", m.ContinuationSaved),
		attribute.String("intentkit.memory.synthesis", m.Outcome),
		attribute.Int("intentkit.memory.entries", m.Entries),
		attribute.Int("intentkit.memory.prompt_chars", m.PromptChars),
	)
}

// WebpageStats records timings and counters without URLs or page data.
type WebpageStats struct {
	Direct, Wait, Render, Clean        time.Duration
	DirectStatus, Attempts, RateLimits int
	SourceBytes, CleanupInputBytes     int
	Cleanup                            string
}

// Record annotates the current tool span before it ends.
func (w *WebpageStats) Record(ctx context.Context) {
	if !Enabled() {
		return
	}
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Int64("intentkit.webpage.direct_ms", w.Direct.Milliseconds()),
		attribute.Int("intentkit.webpage.direct_status", w.DirectStatus),
		attribute.Int64("intentkit.webpage.wait_ms", w.Wait.Milliseconds()),
		attribute.Int64("intentkit.webpage.render_ms", w.Render.Milliseconds()),
		attribute.Int("intentkit.webpage.attempts", w.Attempts),
		attribute.Int("intentkit.webpage.rate_limits", w.RateLimits),
		attribute.String("intentkit.webpage.cleanup", w.Cleanup),
		attribute.Int64("intentkit.webpage.cleanup_ms", w.Clean.Milliseconds()),
		attribute.Int("intentkit.webpage.source_bytes", w.SourceBytes),
		attribute.Int("intentkit.webpage.cleanup_input_bytes", w.CleanupInputBytes),
	)
}

const maxPayload = 64 << 10

// truncate cuts s to at most n bytes on a rune boundary: OTLP rejects
// invalid UTF-8, which would fail the whole export batch.
func truncate(s string, n int) string {
	if cut, ok := textutil.Cut(s, n); ok {
		return cut + "…"
	}
	return s
}

func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}
