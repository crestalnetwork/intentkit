package channels

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// Cache holds short-lived values shared by the instances: claims that
// deduplicate redelivered events or elect one instance for cluster-wide
// work, and platform tokens. Without Redis (one instance) values are kept
// in process.
type Cache struct {
	rdb *redis.Client

	mu    sync.Mutex
	local map[string]entry
	adds  int
}

type entry struct {
	value   string
	expires time.Time
}

// NewCache returns a cache in rdb (nil: in process).
func NewCache(rdb *redis.Client) *Cache {
	return &Cache{rdb: rdb, local: map[string]entry{}}
}

const cachePrefix = "intentkit:cache:"

// Get returns the value of key, "" when missing. When Redis fails, the
// copy this instance set is used.
func (c *Cache) Get(ctx context.Context, key string) string {
	if c.rdb != nil {
		v, err := c.rdb.Get(ctx, cachePrefix+key).Result()
		if err == nil || errors.Is(err, redis.Nil) {
			return v
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.local[key]; ok && time.Now().Before(e.expires) {
		return e.value
	}
	return ""
}

// Set stores value under key for ttl (and a copy in process).
func (c *Cache) Set(ctx context.Context, key, value string, ttl time.Duration) {
	if c.rdb != nil {
		_ = c.rdb.Set(ctx, cachePrefix+key, value, ttl).Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store(key, value, ttl)
}

// Del drops key.
func (c *Cache) Del(ctx context.Context, key string) {
	if c.rdb != nil {
		_ = c.rdb.Del(ctx, cachePrefix+key).Err()
	}
	c.mu.Lock()
	delete(c.local, key)
	c.mu.Unlock()
}

// Once reports whether this is the first claim of key within ttl. When
// Redis fails the claim is granted, so work is repeated rather than lost.
// Del (Forget) gives a claim back.
func (c *Cache) Once(ctx context.Context, key string, ttl time.Duration) bool {
	if c.rdb != nil {
		ok, err := c.rdb.SetNX(ctx, cachePrefix+key, 1, ttl).Result()
		return err != nil || ok
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.local[key]; ok && time.Now().Before(e.expires) {
		return false
	}
	c.store(key, "1", ttl)
	return true
}

// Forget gives a claim back (the work failed and should be retried).
func (c *Cache) Forget(ctx context.Context, key string) { c.Del(ctx, key) }

// store sets a local value, sweeping expired ones now and then. Callers
// hold mu.
func (c *Cache) store(key, value string, ttl time.Duration) {
	now := time.Now()
	c.local[key] = entry{value: value, expires: now.Add(ttl)}
	if c.adds++; c.adds%1024 == 0 {
		for k, e := range c.local {
			if now.After(e.expires) {
				delete(c.local, k)
			}
		}
	}
}
