package systools

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/netguard"
	"github.com/crestalnetwork/intentkit/server/tool"
	"github.com/crestalnetwork/intentkit/server/tool/tooltest"
	"github.com/crestalnetwork/intentkit/server/tracing"
)

type pageTransport func(*http.Request) (*http.Response, error)

func (f pageTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func pageResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func pageEnv(t *testing.T, transport pageTransport) *tool.Env {
	t.Helper()
	env := tooltest.Env(t)
	env.Config.Tools.CloudflareAcct = "account-" + models.NewID()
	env.Config.Tools.CloudflareTok = "private-token"
	env.HTTP = &http.Client{Transport: transport}
	env.Guarded = &http.Client{Transport: pageTransport(func(*http.Request) (*http.Response, error) {
		resp := pageResponse(200, "<html>")
		resp.Header.Set("Content-Type", "text/html")
		return resp, nil
	})}
	t.Cleanup(func() { renderAccounts.Delete(accountPacer(env.Config.Tools.CloudflareAcct).key) })
	return env
}

func TestRenderRetryAfterAndTransientFailure(t *testing.T) {
	for _, status := range []int{429, 503} {
		synctest.Test(t, func(t *testing.T) {
			var calls int
			env := pageEnv(t, func(r *http.Request) (*http.Response, error) {
				calls++
				assert.Equal(t, "Bearer private-token", r.Header.Get("Authorization"))
				assert.Equal(t, http.MethodPost, r.Method)
				time.Sleep(time.Second)
				if calls == 1 {
					resp := pageResponse(status, "private-causes")
					resp.Header.Set("Retry-After", "18")
					return resp, nil
				}
				return pageResponse(200, `{"success":true,"result":"content"}`), nil
			})
			var stats tracing.WebpageStats
			md, err := cloudflareMarkdown(t.Context(), &tool.Scope{Env: env}, "https://example.com", &stats)
			require.NoError(t, err)
			assert.Equal(t, "content", md)
			assert.Equal(t, 2, stats.Attempts)
			assert.InDelta(t, 18.0, stats.Wait.Seconds(), .25)
			assert.Equal(t, 2*time.Second, stats.Render)
			assert.Equal(t, status == 429, stats.RateLimits == 1)
		})
	}
}

func TestRenderFailures(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		after, code string
		attempts    int
	}{
		{"rejected", 422, "", "http_422", 1},
		{"unauthorized", 403, "", "http_403", 1},
		{"api", 200, "", "render_rejected", 1},
		{"busy", 429, "3600", "http_429", 1},
		{"retry limit", 429, "", "http_429", cfMaxAttempts},
		{"transient", 502, "", "http_502", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				env := pageEnv(t, func(*http.Request) (*http.Response, error) {
					resp := pageResponse(tc.status, `{"success":false,"errors":["private-causes"]}`)
					resp.Header.Set("Retry-After", tc.after)
					return resp, nil
				})
				ctx, cancel := context.WithTimeout(t.Context(), pageTimeout)
				defer cancel()
				var stats tracing.WebpageStats
				_, err := cloudflareMarkdown(ctx, &tool.Scope{Env: env}, "https://example.com/private-url", &stats)
				var failure pageError
				require.ErrorAs(t, err, &failure)
				assert.Equal(t, tc.code, failure.ToolErrorCode())
				assert.NotContains(t, err.Error(), "private")
				assert.Equal(t, tc.attempts, stats.Attempts)
				if tc.status == 429 {
					p := accountPacer(env.Config.Tools.CloudflareAcct)
					assert.Greater(t, time.Until(p.next), cfMinInterval)
				}
			})
		})
	}
}

func TestReadWebpageRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		env := pageEnv(t, func(r *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.Contains(t, string(body), "https://example.com")
			if calls == 1 {
				return nil, io.ErrUnexpectedEOF
			}
			return pageResponse(200, `{"success":true,"result":"page    content"}`), nil
		})
		text, failed, err := tooltest.Call(tooltest.Context(env), newWebpageReader(), map[string]any{"url": "https://example.com"})
		require.NoError(t, err)
		assert.False(t, failed)
		assert.Equal(t, "page content", text)
		assert.Equal(t, 2, calls)
	})
}

func TestReadWebpageDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		env := pageEnv(t, func(r *http.Request) (*http.Response, error) {
			calls++
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		env.Guarded = &http.Client{Transport: pageTransport(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		start := time.Now()
		text, failed, err := tooltest.Call(tooltest.Context(env), newWebpageReader(), map[string]any{"url": "https://example.com/private"})
		require.NoError(t, err)
		assert.True(t, failed)
		assert.Contains(t, text, "timed out")
		assert.NotContains(t, text, "private")
		assert.Equal(t, 2, calls)
		assert.Equal(t, pageTimeout, time.Since(start))
	})
}

func TestReadWebpageNeverForwardsBlockedOrCancelledRequests(t *testing.T) {
	env := pageEnv(t, func(*http.Request) (*http.Response, error) {
		t.Error("unexpected render request")
		return nil, errors.New("unexpected request")
	})
	env.Guarded = &http.Client{Transport: pageTransport(func(*http.Request) (*http.Response, error) {
		return nil, netguard.ErrBlocked
	})}
	for _, raw := range []string{"https://example.com/private", "file:///private", "https://private@example.com", "invalid private"} {
		text, failed, err := tooltest.Call(tooltest.Context(env), newWebpageReader(), map[string]any{"url": raw})
		require.NoError(t, err)
		assert.True(t, failed)
		assert.NotContains(t, text, "private")
	}
	ctx, cancel := context.WithCancel(tooltest.Context(env))
	cancel()
	_, _, err := tooltest.Call(ctx, newWebpageReader(), map[string]any{"url": "https://example.com"})
	require.ErrorIs(t, err, context.Canceled)
}

func TestReadWebpageCancelledDuringRendering(t *testing.T) {
	var cancel context.CancelFunc
	env := pageEnv(t, func(r *http.Request) (*http.Response, error) {
		cancel()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(tooltest.Context(env))
	defer cancel()
	_, _, err := tooltest.Call(ctx, newWebpageReader(), map[string]any{"url": "https://example.com"})
	require.ErrorIs(t, err, context.Canceled)
}
