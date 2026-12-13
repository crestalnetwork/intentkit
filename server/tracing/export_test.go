package tracing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/crestalnetwork/intentkit/server/config"
)

type sampleToolError struct{ error }

func (sampleToolError) ToolErrorCode() string { return "claim_too_long" }

func TestOTLP(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=local-test")
	var mu sync.Mutex
	data := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.Equal(t, "local-test", r.Header.Get("Authorization"))
		mu.Lock()
		data[r.URL.Path] = append(data[r.URL.Path], body...)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	ctx := context.Background()
	cfg := &config.Config{OTLPEndpoint: srv.URL, LogfireToken: "never-send"}
	_, _, err := Setup(ctx, cfg, zap.NewNop())
	require.Error(t, err)
	cfg.LogfireToken = ""
	log, stop, err := Setup(ctx, cfg, zap.NewNop())
	require.NoError(t, err)
	ctx, run := StartRun(ctx, Run{
		Input: "private-data", SessionID: "pylf_private-data", UserID: "sk-private-data",
		Metadata: map[string]string{"app_id": "Bearer private-data"},
	})
	id := run.span.SpanContext().TraceID()
	Context(log, ctx).Info("test-log", zap.String("path", "private-data"), zap.Error(errors.New("private-data")))
	log.Warn("dependency unavailable", zap.String("dependency", "postgres"))
	log.Warn("authorization private-data")
	_, done := StartTool(ctx, "read", "private-data")
	done("private-data", fmt.Errorf("private-data: %w", sampleToolError{errors.New("private-data")}))
	run.End("private-data", nil)
	require.NoError(t, stop(ctx))
	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"/v1/logs", "/v1/traces", "/v1/metrics"} {
		require.NotEmpty(t, data[path], path)
		assert.Contains(t, string(data[path]), "service.instance.id")
		assert.NotContains(t, string(data[path]), "private-data")
	}
	assert.Contains(t, string(data["/v1/logs"]), "test-log")
	assert.Contains(t, string(data["/v1/logs"]), "postgres")
	assert.Contains(t, string(data["/v1/traces"]), "intentkit.tool.error_code")
	assert.Contains(t, string(data["/v1/traces"]), "claim_too_long")
	assert.True(t, bytes.Contains(data["/v1/logs"], id[:]))
}
func TestCaptureOptIn(t *testing.T) {
	ended := record(t)
	capture.Store(true)
	_, run := StartRun(t.Context(), Run{Input: "hello"})
	run.End("api_key=hidden", nil)
	a := attrs(ended()[0])
	assert.Equal(t, "hello", a["intentkit.input"].AsString())
	assert.Equal(t, "[redacted]", a["intentkit.output"].AsString())
}
