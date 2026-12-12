package alert

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	"github.com/crestalnetwork/intentkit/server/config"
	"github.com/crestalnetwork/intentkit/server/internal/testdb"
)

// lockedAPI lets the test read what the forwarder goroutine sent.
type lockedAPI struct {
	mu  sync.Mutex
	api fakeAPI
}

func (l *lockedAPI) RoundTrip(r *http.Request) (*http.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.api.RoundTrip(r)
}

func (l *lockedAPI) texts() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, b := range l.api.sent {
		out = append(out, b["text"].(string))
	}
	return out
}

func TestForwardSendsErrorsWithinTheLimit(t *testing.T) {
	api := &lockedAPI{api: fakeAPI{reply: `{"ok":true}`}}
	base := zaptest.NewLogger(t)
	s := New(config.Alert{SlackToken: "x", SlackChannel: "C1"}, &http.Client{Transport: api}, base)
	window := 400 * time.Millisecond
	log := tee(t.Context(), base, newForwarder(s, base, "prod", "v1", 2, window))

	run := log.Named("engine").With(zap.String("agent", "a1"), zap.String("sql", "private SQL value"))
	run.Info("not forwarded")
	for range 4 {
		run.Error("run failed", zap.Error(errors.New("private error detail")))
	}
	require.Eventually(t, func() bool { return len(api.texts()) == 2 }, time.Second, 10*time.Millisecond)
	first := api.texts()[0]
	assert.Contains(t, first, "🚨 ERROR | engine\n📦 v1 | 🌍 prod\n\nrun failed")
	assert.Contains(t, first, `"agent":"a1"`)
	assert.NotContains(t, first, "private")

	time.Sleep(window / 2) // one token back
	run.Error("later")
	require.Eventually(t, func() bool { return len(api.texts()) == 3 }, time.Second, 10*time.Millisecond)
	assert.Contains(t, api.texts()[2], "(2 more errors on this instance were not forwarded)")
}

func TestForwardNeedsAnAlertService(t *testing.T) {
	base := zaptest.NewLogger(t)
	s := New(config.Alert{}, http.DefaultClient, base)
	assert.Same(t, base, Forward(t.Context(), base, s, nil, "prod", "v1"))
}

func TestSharedAlertWindow(t *testing.T) {
	rdb := testdb.Redis(t)
	key := t.Name()
	t.Cleanup(func() { rdb.Del(context.Background(), key) })
	for i := 0; i < forwardBurst+1; i++ {
		got, err := admitShared.Run(t.Context(), rdb, []string{key}, 60, forwardBurst).Int()
		require.NoError(t, err)
		assert.Equal(t, i < forwardBurst, got == 1)
	}
}
