package cnstock

import (
	"context"
	"maps"
	"sync"
	"time"
)

// cacheSize bounds the shared cache. Entries hold compact upstream data
// (kline lines, a few dozen rows), at most a few hundred KB each; fetches in
// flight are never evicted.
const cacheSize = 256

type cacheEntry struct {
	ready   chan struct{} // closed once val and err are set
	val     any
	err     error
	expires time.Time
}

func (e *cacheEntry) done() bool {
	select {
	case <-e.ready:
		return true
	default:
		return false
	}
}

// responseCache shares upstream results across agents for a short TTL.
// Concurrent misses for one key wait on a single upstream fetch; failures
// are not cached.
type responseCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
}

func newResponseCache() *responseCache {
	return &responseCache{entries: map[string]*cacheEntry{}}
}

var shared = newResponseCache()

// cached returns the value stored under key, calling load on a miss. Its
// result is shared across agents, so load may only use the scope's Env,
// never the caller's identity.
func cached[T any](ctx context.Context, key string, ttl time.Duration, load func(context.Context) (T, error)) (T, error) {
	v, err := shared.get(ctx, key, ttl, func(ctx context.Context) (any, error) {
		v, err := load(ctx)
		return v, err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return v.(T), nil
}

func (c *responseCache) get(ctx context.Context, key string, ttl time.Duration, load func(context.Context) (any, error)) (any, error) {
	c.mu.Lock()
	e, ok := c.entries[key]
	if !ok || (e.done() && time.Now().After(e.expires)) {
		c.evictLocked()
		e = &cacheEntry{ready: make(chan struct{})}
		c.entries[key] = e
		// The fetch outlives a cancelled caller so the others still get it.
		go c.fill(context.WithoutCancel(ctx), key, ttl, e, load)
	}
	c.mu.Unlock()
	select {
	case <-e.ready:
		return e.val, e.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *responseCache) fill(ctx context.Context, key string, ttl time.Duration, e *cacheEntry, load func(context.Context) (any, error)) {
	val, err := load(ctx)
	c.mu.Lock()
	e.val, e.err, e.expires = val, err, time.Now().Add(ttl)
	if err != nil && c.entries[key] == e {
		delete(c.entries, key)
	}
	c.mu.Unlock()
	close(e.ready)
}

// evictLocked makes room for one entry: expired entries go first, then the
// one expiring soonest.
func (c *responseCache) evictLocked() {
	if len(c.entries) < cacheSize {
		return
	}
	now := time.Now()
	maps.DeleteFunc(c.entries, func(_ string, e *cacheEntry) bool { return e.done() && now.After(e.expires) })
	if len(c.entries) < cacheSize {
		return
	}
	var oldest string
	for k, e := range c.entries {
		if e.done() && (oldest == "" || e.expires.Before(c.entries[oldest].expires)) {
			oldest = k
		}
	}
	delete(c.entries, oldest)
}
