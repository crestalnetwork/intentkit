package tool

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPErrorCodeOmitsResponse(t *testing.T) {
	err := &HTTPError{Status: http.StatusUnprocessableEntity, Body: "private response"}
	assert.Equal(t, "http_422", err.ToolErrorCode())
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, 8*time.Second, retryAfter(" 8 ", now))
	assert.Equal(t, 10*time.Second, retryAfter(now.Add(10*time.Second).Format(http.TimeFormat), now))
	for _, raw := range []string{"", "-1", "0", "invalid", "99999999999999999999999", now.Add(-time.Second).Format(http.TimeFormat)} {
		assert.Zero(t, retryAfter(raw, now))
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "15")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(strings.Repeat("a", 2048)))
	}))
	defer srv.Close()
	_, err := Do(t.Context(), srv.Client(), Request{Method: http.MethodPost, URL: srv.URL, MaxBytes: 1024})
	var upstream *HTTPError
	require.ErrorAs(t, err, &upstream)
	assert.Equal(t, http.StatusTooManyRequests, upstream.Status)
	assert.Equal(t, strings.Repeat("a", 500)+"...", upstream.Body)
	assert.Equal(t, 15*time.Second, upstream.RetryAfter)
	assert.EqualValues(t, 1, calls.Load())
}

func TestMapSchemaUsesAdditionalProperties(t *testing.T) {
	type in struct {
		Stamps map[string]int `json:"stamps" description:"per coin"`
		Nested struct {
			Tags map[string]string `json:"tags"`
		} `json:"nested"`
	}
	tl := New(Spec{Name: "maps", Description: "d"}, func(context.Context, in) (Result, error) { return Result{}, nil })
	p := tl.Info().Parameters
	stamps := p["stamps"].(map[string]any)
	assert.NotContains(t, stamps, "properties")
	assert.Equal(t, "integer", stamps["additionalProperties"].(map[string]any)["type"])
	tags := p["nested"].(map[string]any)["properties"].(map[string]any)["tags"].(map[string]any)
	assert.Contains(t, tags, "additionalProperties")
}

func TestDoRedactsQueryAndCapsBody(t *testing.T) {
	_, err := Do(context.Background(), http.DefaultClient, Request{URL: "http://127.0.0.1:1/x?auth_token=secret"})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "secret")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", 100)))
	}))
	defer srv.Close()
	_, err = Do(context.Background(), http.DefaultClient, Request{URL: srv.URL, MaxBytes: 50})
	assert.ErrorContains(t, err, "larger than 50 bytes")
	body, err := Do(context.Background(), http.DefaultClient, Request{URL: srv.URL, MaxBytes: 100})
	require.NoError(t, err)
	assert.Len(t, body, 100)
}

func TestSpecAvailableHidesTool(t *testing.T) {
	env := &Env{}
	on := New(Spec{Name: "on", Description: "d"}, func(context.Context, NoInput) (Result, error) { return Result{}, nil })
	off := New(Spec{Name: "off", Description: "d", Available: func(*Env) bool { return false }},
		func(context.Context, NoInput) (Result, error) { return Result{}, nil })
	s := &Scope{Env: env, IsOwnTeam: true}
	assert.True(t, s.Allowed(on))
	assert.False(t, s.Allowed(off))
}
