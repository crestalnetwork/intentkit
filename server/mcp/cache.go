package mcp

import (
	"context"
	"sync"
	"time"
)

// Cache keeps the results of remote lookups (tool lists, sessions) for a
// TTL, bounded in size.
//
// Loads are shared by concurrent callers and run detached from them, so a
// caller that gives up early (a run's bind deadline) still leaves a warm
// entry for the next run. An expired value is served while one background
// reload runs, and keeps being served while reloads fail, up to MaxStale
// (past it, callers wait for the reload). A failed load is remembered for
// ErrorTTL: no reload starts meanwhile, and without a value the error is
// returned at once, so a server that is down costs the next runs nothing.
type Cache[V any] struct {
	// TTL is how long a value is fresh.
	TTL time.Duration
	// MaxStale is how long past TTL a value may still be served while
	// reloads fail (0: forever).
	MaxStale time.Duration
	// ErrorTTL is how long a failed load is remembered (default 30s).
	ErrorTTL time.Duration
	// Max bounds the entries (default 1024).
	Max int

	mu    sync.Mutex
	items map[string]*cacheItem[V]
}

// loadTimeout bounds one cache load.
const loadTimeout = time.Minute

type cacheItem[V any] struct {
	val    V
	ok     bool      // val is set
	at     time.Time // when val was loaded
	err    error     // last failed load
	errAt  time.Time
	loaded chan struct{} // non-nil while a load runs; closed when it ends
}

// Get returns the value of key, loading it when missing or expired.
func (c *Cache[V]) Get(ctx context.Context, key string, load func(context.Context) (V, error)) (V, error) {
	now := time.Now()
	c.mu.Lock()
	if c.items == nil {
		c.items = map[string]*cacheItem[V]{}
	}
	it := c.items[key]
	if it == nil {
		c.makeRoom()
		it = &cacheItem[V]{}
		c.items[key] = it
	}
	recentErr := it.err != nil && now.Sub(it.errAt) < c.errorTTL()
	if it.ok {
		age := now.Sub(it.at)
		if age >= c.TTL && it.loaded == nil && !recentErr {
			c.startLoad(ctx, it, load)
		}
		if age < c.TTL || c.MaxStale == 0 || age < c.TTL+c.MaxStale || it.loaded == nil {
			v := it.val
			c.mu.Unlock()
			return v, nil
		}
	} else if recentErr {
		err := it.err
		c.mu.Unlock()
		var zero V
		return zero, err
	} else if it.loaded == nil {
		c.startLoad(ctx, it, load)
	}
	loaded := it.loaded
	c.mu.Unlock()

	select {
	case <-loaded:
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if it.ok {
		return it.val, nil
	}
	return it.val, it.err
}

// Delete drops key, so the next Get loads it again.
func (c *Cache[V]) Delete(key string) {
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}

// startLoad runs load in the background. Called with mu held.
func (c *Cache[V]) startLoad(ctx context.Context, it *cacheItem[V], load func(context.Context) (V, error)) {
	done := make(chan struct{})
	it.loaded = done
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), loadTimeout)
	go func() {
		defer cancel()
		v, err := load(lctx)
		c.mu.Lock()
		if err == nil {
			it.val, it.ok, it.at, it.err = v, true, time.Now(), nil
		} else {
			it.err, it.errAt = err, time.Now()
		}
		it.loaded = nil
		// A key deleted or evicted meanwhile stays out; its waiters still
		// get this result.
		c.mu.Unlock()
		close(done)
	}()
}

func (c *Cache[V]) errorTTL() time.Duration {
	if c.ErrorTTL > 0 {
		return c.ErrorTTL
	}
	return 30 * time.Second
}

// makeRoom evicts the idle entry loaded longest ago (failed ones first)
// when the cache is full. Called with mu held.
func (c *Cache[V]) makeRoom() {
	limit := c.Max
	if limit <= 0 {
		limit = 1024
	}
	if len(c.items) < limit {
		return
	}
	oldest := ""
	var at time.Time
	for k, it := range c.items {
		if it.loaded == nil && (oldest == "" || it.at.Before(at)) {
			oldest, at = k, it.at
		}
	}
	if oldest != "" {
		delete(c.items, oldest)
	}
}
