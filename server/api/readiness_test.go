package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/tool"
)

type probeStore struct {
	tool.Storage
	err error
}

func (p probeStore) Ping(context.Context) error { return p.err }

func checkReadiness(t *testing.T, env *tool.Env, mode Mode, ready bool) {
	t.Helper()
	h, err := New(Options{Env: env, Mode: mode})
	require.NoError(t, err)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/ready", nil))
	assert.Equal(t, "no-store", res.Header().Get("Cache-Control"))
	if ready {
		assert.Equal(t, http.StatusOK, res.Code)
		assert.JSONEq(t, `{"status":"ready"}`, res.Body.String())
	} else {
		assert.Equal(t, http.StatusServiceUnavailable, res.Code)
		assert.JSONEq(t, `{"status":"not_ready"}`, res.Body.String())
	}
	res = httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/health", nil))
	assert.Equal(t, http.StatusOK, res.Code)
	assert.JSONEq(t, `{"status":"healthy"}`, res.Body.String())
}

func TestReadiness(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	env := &tool.Env{Config: &config.Config{}, Log: zap.New(core)}
	checkReadiness(t, env, ModeTeam, false)
	env.DB = testdb.New(t)
	checkReadiness(t, env, ModeLocal, true)
	env.Storage = probeStore{err: errors.New("private-bucket")}
	checkReadiness(t, env, ModeTeam, false)
	last := logs.All()[logs.Len()-1]
	assert.Equal(t, "dependency unavailable", last.Message)
	assert.Equal(t, map[string]any{"dependency": "storage"}, last.ContextMap())
	env.Storage = probeStore{}
	checkReadiness(t, env, ModeTeam, true)
	db, err := env.DB.DB()
	require.NoError(t, err)
	require.NoError(t, db.Close())
	checkReadiness(t, env, ModeLocal, false)
}

func TestReadinessRedis(t *testing.T) {
	env := &tool.Env{DB: testdb.New(t), Config: &config.Config{}, Log: zap.NewNop()}
	env.Config.Redis.Host = "configured"
	checkReadiness(t, env, ModeTeam, false)
	env.Redis = testdb.Redis(t)
	checkReadiness(t, env, ModeTeam, true)
	require.NoError(t, env.Redis.Close())
	checkReadiness(t, env, ModeTeam, false)
}

func TestReadinessBurstsAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		core, logs := observer.New(zap.InfoLevel)
		p := &readinessProbe{log: zap.New(core)}
		var calls atomic.Int32
		healthy := false
		for _, name := range []string{"postgres", "redis", "storage"} {
			p.add(name, func(ctx context.Context) bool {
				calls.Add(1)
				time.Sleep(probeTimeout / 2)
				return ctx.Err() == nil && (name != "redis" || healthy)
			})
		}
		start := time.Now()
		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() { assert.False(t, p.ready(t.Context())) })
		}
		wg.Wait()
		assert.Equal(t, probeTimeout/2, time.Since(start))
		assert.False(t, p.ready(t.Context()))
		assert.EqualValues(t, 3, calls.Load())
		time.Sleep(probeTTL + time.Millisecond)
		assert.False(t, p.ready(t.Context()))
		assert.Equal(t, 1, logs.Len())
		time.Sleep(probeTTL + time.Millisecond)
		healthy = true
		assert.True(t, p.ready(t.Context()))
		assert.EqualValues(t, 9, calls.Load())
		require.Len(t, logs.All(), 2)
		assert.Equal(t, "dependency recovered", logs.All()[1].Message)
	})
}

func TestReadinessTimeoutAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := &readinessProbe{log: zap.NewNop()}
		p.add("slow", func(ctx context.Context) bool {
			calls.Add(1)
			<-ctx.Done()
			time.Sleep(3 * probeTimeout) // Simulate a driver that is slow to stop.
			return false
		})
		e := echo.New()
		e.GET("/ready", p.serve)
		client, cancel := context.WithCancel(t.Context())
		go func() { time.Sleep(time.Millisecond); cancel() }()
		assert.False(t, p.ready(client))
		start := time.Now()
		res := httptest.NewRecorder()
		e.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/ready", nil))
		assert.Equal(t, http.StatusServiceUnavailable, res.Code)
		assert.Equal(t, probeTimeout, time.Since(start))
		// A new waiter still joins the same slow check until the driver exits.
		assert.False(t, p.ready(t.Context()))
		assert.EqualValues(t, 1, calls.Load())
	})
}
