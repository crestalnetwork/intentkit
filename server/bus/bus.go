// Package bus tells the other instances to drop in-process cache entries a
// write made stale, over Redis pub/sub. The writing instance drops its own
// entry itself; Publish reaches the rest at once instead of after the
// cache's TTL. The TTL stays the backstop: a message sent while an
// instance was not subscribed is lost, so every (re)subscription drops
// everything.
// Without Redis there is no one to tell. A nil *Bus does nothing.
package bus

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/xid"
	"go.uber.org/zap"
)

const channel = "intentkit:invalidate"

// Bus carries invalidations between the instances sharing a Redis.
type Bus struct {
	rdb *redis.Client
	log *zap.Logger
	// id marks this instance's messages, which it skips.
	id string

	mu       sync.RWMutex
	handlers map[string][]func(key string)
}

// New returns the bus; Run delivers other instances' messages.
func New(rdb *redis.Client, log *zap.Logger) *Bus {
	return &Bus{rdb: rdb, log: log.Named("bus"), id: xid.New().String(), handlers: map[string][]func(string){}}
}

// On makes other instances' messages on topic call drop with their key;
// "" means everything (after a reconnect). Register before Run.
func (b *Bus) On(topic string, drop func(key string)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[topic] = append(b.handlers[topic], drop)
}

// Publish tells the other instances to drop key under topic, in the
// background: a slow Redis must not hold up the write. Failures are logged;
// their entries then expire on their own.
func (b *Bus) Publish(ctx context.Context, topic, key string) {
	if b == nil || b.rdb == nil {
		return
	}
	// Topics are constants and keys ids, so NUL separates them safely.
	payload := b.id + "\x00" + topic + "\x00" + key
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := b.rdb.Publish(ctx, channel, payload).Err(); err != nil {
			b.log.Warn("publish invalidation", zap.String("topic", topic), zap.Error(err))
		}
	}()
}

// Run delivers messages until ctx ends.
func (b *Bus) Run(ctx context.Context) {
	if b == nil || b.rdb == nil {
		return
	}
	sub := b.rdb.Subscribe(ctx, channel)
	defer func() { _ = sub.Close() }()
	ch := sub.ChannelWithSubscriptions()
	for {
		select {
		case <-ctx.Done():
			return
		case m, ok := <-ch:
			if !ok {
				b.log.Warn("invalidation bus closed; other instances' writes reach this one after the TTLs only")
				return
			}
			switch m := m.(type) {
			case *redis.Subscription:
				// Messages sent before this (re)subscription were missed:
				// at a first start the caches are still empty.
				b.log.Info("invalidation bus subscribed; dropping cached entries")
				b.dropAll()
			case *redis.Message:
				b.deliver(m.Payload)
			}
		}
	}
}

func (b *Bus) deliver(payload string) {
	id, rest, ok := strings.Cut(payload, "\x00")
	topic, key, ok2 := strings.Cut(rest, "\x00")
	if !ok || !ok2 || key == "" {
		b.log.Warn("malformed invalidation", zap.String("payload", payload))
		return
	}
	if id == b.id {
		return
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, drop := range b.handlers[topic] {
		drop(key)
	}
}

func (b *Bus) dropAll() {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, hs := range b.handlers {
		for _, drop := range hs {
			drop("")
		}
	}
}
