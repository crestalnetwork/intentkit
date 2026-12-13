package tracing

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelzap"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/crestalnetwork/intentkit/server/config"
)

func tracer() trace.Tracer { return otel.Tracer("intentkit") }

// Setup installs direct OTLP/HTTP export. The generic exporter honors
// OTEL_EXPORTER_OTLP_HEADERS. A Logfire token only goes to a Logfire host.
func Setup(ctx context.Context, cfg *config.Config, log *zap.Logger) (*zap.Logger, func(context.Context) error, error) {
	noOp := func(context.Context) error { return nil }
	base := strings.TrimRight(cfg.OTLPEndpoint, "/")
	if base == "" && cfg.LogfireToken == "" {
		return log, noOp, nil
	}
	if base == "" {
		base = "https://logfire-us.pydantic.dev"
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return log, noOp, errors.New("invalid OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	to := []otlptracehttp.Option{otlptracehttp.WithEndpointURL(base + "/v1/traces")}
	lo := []otlploghttp.Option{otlploghttp.WithEndpointURL(base + "/v1/logs")}
	mo := []otlpmetrichttp.Option{otlpmetrichttp.WithEndpointURL(base + "/v1/metrics")}
	if cfg.LogfireToken != "" {
		if base != "https://logfire-us.pydantic.dev" && base != "https://logfire-eu.pydantic.dev" {
			return log, noOp, errors.New("LOGFIRE_TOKEN requires the US or EU Logfire endpoint")
		}
		h := map[string]string{"Authorization": cfg.LogfireToken}
		to = append(to, otlptracehttp.WithHeaders(h))
		lo = append(lo, otlploghttp.WithHeaders(h))
		mo = append(mo, otlpmetrichttp.WithHeaders(h))
	}
	te, err := otlptracehttp.New(ctx, to...)
	if err != nil {
		return log, noOp, err
	}
	le, err := otlploghttp.New(ctx, lo...)
	if err != nil {
		_ = te.Shutdown(ctx)
		return log, noOp, err
	}
	me, err := otlpmetrichttp.New(ctx, mo...)
	if err != nil {
		_ = te.Shutdown(ctx)
		_ = le.Shutdown(ctx)
		return log, noOp, err
	}
	res := resource.NewSchemaless(attribute.String("service.name", cfg.OTELService), attribute.String("service.version", cfg.Release), attribute.String("deployment.environment.name", cfg.Env))
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(te, sdktrace.WithMaxQueueSize(1024), sdktrace.WithMaxExportBatchSize(64)), sdktrace.WithResource(res))
	lp := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(le)))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(me)))
	_, err = mp.Meter("intentkit").Int64ObservableGauge("go.goroutine.count", metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
		o.Observe(int64(runtime.NumGoroutine()))
		return nil
	}))
	if err != nil {
		log.Warn("runtime metric unavailable")
	}
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	capture.Store(cfg.CaptureContent)
	enabled.Store(true)
	logger := log.WithOptions(zap.WrapCore(func(c zapcore.Core) zapcore.Core {
		return zapcore.NewTee(c, safeCore{otelzap.NewCore("intentkit", otelzap.WithLoggerProvider(lp))})
	}))
	return logger, func(ctx context.Context) error {
		enabled.Store(false)
		capture.Store(false)
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		return errors.Join(tp.Shutdown(ctx), lp.Shutdown(ctx), mp.Shutdown(ctx))
	}, nil
}

var sensitive = regexp.MustCompile(`(?i)(authorization|password|passphrase|mnemonic|seed.?phrase|secret|api.?key|access.?token|private.?key|bearer\s|sk-[a-z0-9]|[0-9a-f]{64}|[0-9]{6,}:[a-z0-9_-]{20,}|pylf_)`)

func scrub(v string) string {
	if sensitive.MatchString(v) {
		return "[redacted]"
	}
	return truncate(v, maxPayload)
}

// safeCore filters only the external copy. Error text, stacks, prompts,
// query strings and arbitrary structured fields stay out of exported logs.
type safeCore struct{ zapcore.Core }

func (s safeCore) With(f []zapcore.Field) zapcore.Core { return safeCore{s.Core.With(safeFields(f))} }
func (s safeCore) Check(e zapcore.Entry, c *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if e.Level >= zapcore.InfoLevel && s.Enabled(e.Level) {
		return c.AddCore(e, s)
	}
	return c
}
func (s safeCore) Write(e zapcore.Entry, f []zapcore.Field) error {
	e.Message = scrub(e.Message)
	e.Stack = ""
	return s.Core.Write(e, safeFields(f))
}
func safeFields(fields []zapcore.Field) []zapcore.Field {
	out := make([]zapcore.Field, 0, len(fields))
	for _, f := range fields {
		if f.Type == zapcore.ErrorType {
			out = append(out, zap.String("error.type", fmt.Sprintf("%T", f.Interface)))
			continue
		}
		if _, ok := f.Interface.(context.Context); ok {
			out = append(out, f)
			continue
		}
		switch f.Key {
		case "agent", "team", "job", "tool", "task", "execution", "model", "mode", "sqlstate", "channel", "method", "route", "status", "elapsed", "rows", "tokens", "messages":
			switch f.Type {
			case zapcore.StringType:
				f.String = scrub(f.String)
			case zapcore.Int64Type, zapcore.Int32Type, zapcore.DurationType:
			default:
				continue
			}
			out = append(out, f)
		}
	}
	return out
}

// Operation traces an application boundary without collecting request bodies.
func Operation(ctx context.Context, name string) (context.Context, func(error)) {
	if !Enabled() {
		return ctx, func(error) {}
	}
	ctx, span := tracer().Start(ctx, name)
	return ctx, func(err error) { status(span, err); span.End() }
}

// StartHTTP traces the matched route template. Never pass a raw URL or
// path here, since webhook parameters and query strings may be private.
func StartHTTP(ctx context.Context, method, route string) (context.Context, func(int)) {
	if !Enabled() {
		return ctx, func(int) {}
	}
	ctx, span := tracer().Start(ctx, method+" "+route,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("http.request.method", method), attribute.String("http.route", route)))
	return ctx, func(code int) {
		span.SetAttributes(attribute.Int("http.response.status_code", code))
		if code >= 500 {
			span.SetStatus(codes.Error, "")
			span.SetAttributes(attribute.String("error.type", strconv.Itoa(code)))
		}
		span.End()
	}
}

// Context links a log record to its active span without serializing the request.
func Context(log *zap.Logger, ctx context.Context) *zap.Logger {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return log
	}
	return log.With(zap.Field{Type: zapcore.SkipType, Interface: trace.ContextWithSpanContext(context.Background(), sc)})
}
