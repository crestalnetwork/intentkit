package rlock

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/xid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/crestalnetwork/intentkit/server/internal/testdb"
)

func BenchmarkIndependentKeys(b *testing.B) {
	var id atomic.Int64
	locks := NewLocker(nil, nil)
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		key := fmt.Sprintf("thread-%d", id.Add(1))
		for pb.Next() {
			release, err := locks.Acquire(b.Context(), key, 0)
			if err != nil {
				b.Error(err)
				return
			}
			release()
		}
	})
}

func testExclusion(t *testing.T, rdb *redis.Client) {
	ctx := context.Background()
	l := NewLocker(rdb, nil)
	key := "intentkit:test:lock:" + xid.New().String()
	release, err := l.Acquire(ctx, key, 0)
	require.NoError(t, err, "a free lock is taken without waiting")

	// With Redis a second locker stands in for another instance; without
	// it, locks are per process, so contend on the same locker.
	other := l
	if rdb != nil {
		other = NewLocker(rdb, nil)
	}
	_, err = other.Acquire(ctx, key, 0)
	assert.ErrorIs(t, err, ErrBusy)
	_, err = other.Acquire(ctx, key, 200*time.Millisecond)
	assert.ErrorIs(t, err, ErrBusy)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = other.Acquire(cctx, key, time.Minute)
	assert.ErrorIs(t, err, context.Canceled)

	// A waiter gets the lock once it is released.
	go func() {
		time.Sleep(200 * time.Millisecond)
		release()
	}()
	again, err := other.Acquire(ctx, key, 5*time.Second)
	require.NoError(t, err)
	release() // a second release does nothing, and never frees the new owner's lock
	_, err = l.Acquire(ctx, key, 0)
	assert.ErrorIs(t, err, ErrBusy)
	again()
	assertNoWaiters(t, l)
	assertNoWaiters(t, other)
}

func assertNoWaiters(t *testing.T, l *Locker) {
	t.Helper()
	for i := range l.buckets {
		assert.Empty(t, l.buckets[i].keys, "unused lock entries must be dropped")
	}
}

func TestConcurrentLockKeys(t *testing.T) {
	l := NewLocker(nil, nil)
	var active [137]atomic.Int32
	var wg sync.WaitGroup
	for worker := range 96 {
		wg.Go(func() {
			for i := range 120 {
				key := (i + worker%11) % len(active)
				release, err := l.Acquire(t.Context(), fmt.Sprint(key), 5*time.Second)
				if err != nil {
					t.Error(err)
					return
				}
				if active[key].Add(1) != 1 {
					t.Errorf("two owners of key %d", key)
				}
				active[key].Add(-1)
				release()
				release()
			}
		})
	}
	wg.Wait()
	assertNoWaiters(t, l)
}

func TestLockLocal(t *testing.T) {
	testExclusion(t, nil)
}

func TestLockRedis(t *testing.T) {
	rdb := testdb.Redis(t)
	testExclusion(t, rdb)

	// The holder renews the TTL, so a long operation keeps its lock.
	ctx := context.Background()
	l := NewLocker(rdb, nil)
	l.ttl = 300 * time.Millisecond
	key := "intentkit:test:lock:" + xid.New().String()
	release, err := l.Acquire(ctx, key, 0)
	require.NoError(t, err)
	time.Sleep(time.Second)
	assert.EqualValues(t, 1, rdb.Exists(ctx, key).Val())
	release()
	assert.Zero(t, rdb.Exists(ctx, key).Val())

	// A lost lock (lapsed, taken by another owner) stops renewing, and its
	// release leaves the new owner's key alone.
	release, err = l.Acquire(ctx, key, 0)
	require.NoError(t, err)
	require.NoError(t, rdb.Set(ctx, key, "other", time.Minute).Err())
	time.Sleep(300 * time.Millisecond)
	release()
	assert.Equal(t, "other", rdb.Get(ctx, key).Val())
	assert.Greater(t, rdb.TTL(ctx, key).Val(), 50*time.Second, "never renewed by the old owner")
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = l.Acquire(cctx, key+":free", 0)
	assert.ErrorIs(t, err, context.Canceled, "a done context takes no lock")

	// Renewal and release only touch the owner's key.
	t.Cleanup(func() { _ = rdb.Del(context.Background(), key).Err() })
	require.NoError(t, rdb.Set(ctx, key, "x", time.Minute).Err())
	n, err := Renew(ctx, rdb, key, "a", time.Second).Int()
	require.NoError(t, err)
	assert.Zero(t, n)
	require.NoError(t, Release(ctx, rdb, key, "a"))
	assert.Equal(t, "x", rdb.Get(ctx, key).Val())
	pipe := rdb.Pipeline()
	cmd := Renew(ctx, pipe, key, "x", time.Second)
	_, err = pipe.Exec(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 1, cmd.Val())
}
