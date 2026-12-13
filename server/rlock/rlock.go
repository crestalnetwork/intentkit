// Package rlock is the lock the instances coordinate with: in Redis an
// expiring key holding its owner's token. The owner renews it while it
// works and only the owner deletes it, so a crashed owner frees it after
// the TTL and a late release never frees another owner's lock. Waiters in
// one process queue in process first, so at most one of them polls Redis;
// without Redis that in-process lock is the whole lock.
package rlock

import (
	"context"
	"errors"
	"hash/maphash"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/xid"
	"go.uber.org/zap"
)

// ErrBusy reports a lock still held when the wait ran out.
var ErrBusy = errors.New("lock busy")

// defaultTTL is a lock's lifetime without renewal: how long a crashed
// owner keeps it.
const defaultTTL = 30 * time.Second

// A busy Redis lock is polled with jittered backoff between these.
const (
	pollMin = 50 * time.Millisecond
	pollMax = 500 * time.Millisecond
)

var (
	renewScript   = redis.NewScript(`if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("pexpire", KEYS[1], ARGV[2]) end return 0`)
	releaseScript = redis.NewScript(`if redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) end return 0`)
)

// Renew extends key's TTL while token owns it: the reply is 1, or 0 when
// the lock was lost. Queued on a pipeline the script goes in full, since a
// pipeline cannot fall back from EVALSHA.
func Renew(ctx context.Context, c redis.Scripter, key, token string, ttl time.Duration) *redis.Cmd {
	if _, ok := c.(redis.Pipeliner); ok {
		return renewScript.Eval(ctx, c, []string{key}, token, ttl.Milliseconds())
	}
	return renewScript.Run(ctx, c, []string{key}, token, ttl.Milliseconds())
}

// Release deletes key if token still owns it, even when ctx is done (the
// work it guarded may have been cancelled).
func Release(ctx context.Context, c redis.Scripter, key, token string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return releaseScript.Run(ctx, c, []string{key}, token).Err()
}

// Locker hands out named locks.
type Locker struct {
	rdb *redis.Client // nil: this process only
	log *zap.Logger
	ttl time.Duration

	// Independent conversations can register and release concurrently.
	// The key still has exactly one wait queue in this process.
	buckets [32]lockBucket
}

var bucketSeed = maphash.MakeSeed()

type lockBucket struct {
	mu   sync.Mutex
	keys map[string]*localLock
}

type localLock struct {
	ch   chan struct{}
	refs int
}

// NewLocker returns a locker over rdb (nil for a single instance); log
// reports lost renewals and failed releases.
func NewLocker(rdb *redis.Client, log *zap.Logger) *Locker {
	if log == nil {
		log = zap.NewNop()
	}
	return &Locker{rdb: rdb, log: log, ttl: defaultTTL}
}

// Acquire takes key, waiting up to wait in all (in process, then in
// Redis; 0 tries once), and returns its release function, which is safe
// to call twice; ErrBusy when the lock stays held.
func (l *Locker) Acquire(ctx context.Context, key string, wait time.Duration) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	releaseLocal, err := l.acquireLocal(ctx, key, wait)
	if err != nil || l.rdb == nil {
		return releaseLocal, err
	}
	releaseRedis, err := l.acquireRedis(ctx, key, time.Until(deadline))
	if err != nil {
		releaseLocal()
		return nil, err
	}
	return func() {
		releaseRedis()
		releaseLocal()
	}, nil
}

func (l *Locker) acquireLocal(ctx context.Context, key string, wait time.Duration) (func(), error) {
	b := &l.buckets[maphash.String(bucketSeed, key)%uint64(len(l.buckets))]
	b.mu.Lock()
	e := b.keys[key]
	if e == nil {
		if b.keys == nil {
			b.keys = make(map[string]*localLock)
		}
		e = &localLock{ch: make(chan struct{}, 1)}
		b.keys[key] = e
	}
	e.refs++
	b.mu.Unlock()

	leave := func() {
		b.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(b.keys, key)
		}
		b.mu.Unlock()
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			<-e.ch
			leave()
		})
	}
	// A free lock is taken without waiting (a zero timer would race it).
	select {
	case e.ch <- struct{}{}:
		return release, nil
	default:
	}
	if wait <= 0 {
		leave()
		return nil, ErrBusy
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case e.ch <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	case <-timer.C:
		leave()
		return nil, ErrBusy
	}
}

// acquireRedis takes key in Redis, polling a busy key up to wait, and
// renews it every third of the TTL until released.
func (l *Locker) acquireRedis(ctx context.Context, key string, wait time.Duration) (func(), error) {
	token := xid.New().String()
	deadline := time.Now().Add(wait)
	poll := pollMin
	for {
		ok, err := l.rdb.SetNX(ctx, key, token, l.ttl).Result()
		if err != nil {
			return nil, err
		}
		if ok {
			break
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, ErrBusy
		}
		t := time.NewTimer(min(poll/2+rand.N(poll/2+1), left))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
		poll = min(poll*2, pollMax)
	}
	stop := make(chan struct{})
	go l.renew(key, token, stop)
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			if err := Release(context.Background(), l.rdb, key, token); err != nil {
				l.log.Warn("release lock", zap.String("lock", key), zap.Error(err))
			}
		})
	}, nil
}

func (l *Locker) renew(key, token string, stop <-chan struct{}) {
	t := time.NewTicker(l.ttl / 3)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		n, err := Renew(ctx, l.rdb, key, token, l.ttl).Int()
		cancel()
		select {
		case <-stop:
			return // released meanwhile: the key is gone on purpose
		default:
		}
		switch {
		case err != nil:
			// Retried: the key outlives a failed round trip.
			l.log.Warn("lock renewal failed", zap.String("lock", key), zap.Error(err))
		case n == 0:
			// Lapsed or taken: the lock may be held elsewhere now.
			l.log.Warn("lock lost", zap.String("lock", key))
			return
		}
	}
}
