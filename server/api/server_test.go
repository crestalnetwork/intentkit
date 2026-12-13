package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

func TestHTTPTracing(t *testing.T) {
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.NotContains(t, string(data), "private-input")
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer collector.Close()
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	defer otel.SetMeterProvider(otel.GetMeterProvider())
	cfg := &config.Config{OTLPEndpoint: collector.URL}
	core, entries := observer.New(zap.ErrorLevel)
	log, stop, err := tracing.Setup(t.Context(), cfg, zap.New(core))
	require.NoError(t, err)
	defer func() { assert.NoError(t, stop(t.Context())) }()
	rec := tracetest.NewSpanRecorder()
	otel.GetTracerProvider().(*sdktrace.TracerProvider).RegisterSpanProcessor(rec)
	h, err := New(Options{Env: &tool.Env{Config: cfg, Log: log}, Mode: ModeLocal})
	require.NoError(t, err)
	const route = "/test/:id"
	h.GET(route, func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) })
	h.POST(route, func(*echo.Context) error { return validation("private-input") })
	h.PUT(route, func(*echo.Context) error { panic("private-input") })
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/ready", nil))
	assert.Empty(t, rec.Ended())

	for i, tc := range []struct {
		method string
		status int
		code   codes.Code
	}{
		{http.MethodGet, http.StatusNoContent, codes.Unset},
		{http.MethodPost, http.StatusUnprocessableEntity, codes.Unset},
		{http.MethodPut, http.StatusInternalServerError, codes.Error},
	} {
		req := httptest.NewRequest(tc.method, "/test/private-input?q=private-input", nil)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		assert.Equal(t, tc.status, res.Code)
		require.Len(t, rec.Ended(), i+1)
		span := rec.Ended()[i]
		assert.Equal(t, trace.SpanKindServer, span.SpanKind())
		assert.Equal(t, tc.method+" "+route, span.Name())
		assert.Equal(t, tc.code, span.Status().Code)
		assert.Contains(t, span.Attributes(), attribute.String("http.route", route))
		assert.Contains(t, span.Attributes(), attribute.String("http.request.method", tc.method))
		assert.Contains(t, span.Attributes(), attribute.Int("http.response.status_code", tc.status))
	}

	failures := entries.FilterMessage("request failed").All()
	require.Len(t, failures, 1)
	var logged trace.SpanContext
	for _, f := range failures[0].Context {
		if ctx, ok := f.Interface.(context.Context); ok {
			logged = trace.SpanContextFromContext(ctx)
		}
	}
	assert.Equal(t, rec.Ended()[2].SpanContext().TraceID(), logged.TraceID())

	// Unrecognized verbs also come from the caller. They must not create
	// unbounded span names or expose the verb in exported request logs.
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest("private-input", "/test/private-input", nil))
	require.Equal(t, http.StatusNotFound, res.Code)
	require.Len(t, rec.Ended(), 4)
	assert.Contains(t, rec.Ended()[3].Attributes(), attribute.String("http.request.method", "_OTHER"))
}
