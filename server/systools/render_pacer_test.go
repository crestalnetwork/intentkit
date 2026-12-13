package systools

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
	"github.com/crestalnetwork/intentkit/server/models"
)

func TestRenderPacerCancellationAndHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &renderPacer{}
		start := time.Now()
		require.NoError(t, p.wait(t.Context(), nil))
		ctx, cancel := context.WithCancel(t.Context())
		go func() { time.Sleep(time.Second); cancel() }()
		require.ErrorIs(t, p.wait(ctx, nil), context.Canceled)
		// No slot was consumed by the cancelled waiter.
		require.NoError(t, p.wait(t.Context(), nil))
		assert.InDelta(t, cfMinInterval.Seconds(), time.Since(start).Seconds(), 0.25)
		start = time.Now()
		go func() {
			time.Sleep(time.Second)
			p.hold(t.Context(), nil, 20*time.Second)
			p.hold(t.Context(), nil, time.Second)
		}()
		require.NoError(t, p.wait(t.Context(), nil))
		assert.InDelta(t, 21, time.Since(start).Seconds(), 0.25)
		short, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		before := time.Now()
		require.ErrorContains(t, p.wait(short, nil), "busy")
		assert.Equal(t, before, time.Now())
	})
}

func TestRenderPacerReplicas(t *testing.T) {
	rdb := testdb.Redis(t)
	account := "private-account-" + models.NewID()
	p := accountPacer(account)
	assert.Same(t, p, accountPacer(account))
	assert.NotContains(t, p.key, account)
	other := accountPacer(account + "-other")
	assert.NotEqual(t, p.key, other.key)
	t.Cleanup(func() {
		renderAccounts.Delete(p.key)
		renderAccounts.Delete(other.key)
	})
	var winners atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			// Separate local state with only Redis shared between replicas.
			instance := &renderPacer{key: p.key}
			if instance.claim(t.Context(), rdb) == 0 {
				winners.Add(1)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, winners.Load())
	assert.Zero(t, other.claim(t.Context(), rdb))
	p.hold(t.Context(), rdb, 30*time.Second)
	peer := &renderPacer{key: p.key}
	peer.hold(t.Context(), rdb, time.Second)
	assert.Greater(t, rdb.PTTL(t.Context(), p.key).Val(), 25*time.Second)
	peer = &renderPacer{key: p.key}
	assert.Greater(t, peer.claim(t.Context(), rdb), 25*time.Second)
	// An outage must not discard the locally mirrored cooldown.
	require.NoError(t, rdb.Close())
	assert.Positive(t, peer.claim(t.Context(), rdb))
	fallback := &renderPacer{key: p.key}
	assert.Zero(t, fallback.claim(t.Context(), rdb))
	assert.Positive(t, fallback.claim(t.Context(), rdb))
}
